package p6a

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// v2 adds optional partitioned inputs, receipts and path predicates. It uses strict JSON objects inside a protobuf bytes envelope. Changing
// the request, response, or index compatibility contract requires a new
// service version. No data directory or database connection crosses it.
const (
	rpcService        = "phebs.p6a.v2.Worker"
	rpcPrefix         = "/" + rpcService + "/"
	rpcRequestLimit   = 1 << 20
	rpcResponseLimit  = 4 << 20
	rpcQueryLimit     = 32 << 20
	rpcTargetLimit    = 64
	rpcControlTimeout = 3 * time.Second
	rpcBuildTimeout   = 2 * time.Minute
	rpcSearchTimeout  = 10 * time.Second
)

var errRPCUnavailable = errors.New("worker unavailable")

// Each side trusts only the provisioned leaf for the opposite role. Keep
// standard validity, usage, and hostname verification enabled as well.
func rpcTLS(own tls.Certificate, peer *x509.Certificate, name string, server bool) (*tls.Config, error) {
	if peer == nil || name == "" || peer.VerifyHostname(name) != nil ||
		len(own.Certificate) == 0 || own.PrivateKey == nil {
		return nil, errors.New("invalid worker RPC identity")
	}
	roots := x509.NewCertPool()
	roots.AddCert(peer)
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{own},
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || !s.PeerCertificates[0].Equal(peer) {
				return errors.New("unexpected worker RPC identity")
			}
			return nil
		},
	}
	if server {
		cfg.ClientCAs, cfg.ClientAuth = roots, tls.RequireAndVerifyClientCert
	} else {
		cfg.RootCAs, cfg.ServerName = roots, name
	}
	return cfg, nil
}

func rpcEncode(v any, limit int) (*wrapperspb.BytesValue, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > limit {
		return nil, errRPCUnavailable
	}
	return wrapperspb.Bytes(b), nil
}

func rpcDecode(msg *wrapperspb.BytesValue, v any) error {
	b := msg.Value
	if len(b) == 0 || b[0] != '{' {
		return errRPCUnavailable
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.InputOffset() != int64(len(b)) {
		return errRPCUnavailable
	}
	return nil
}

func rpcStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, search.ErrInvalidQuery):
		return status.Error(codes.InvalidArgument, search.ErrInvalidQuery.Error())
	case errors.Is(err, search.ErrScopeNotFound):
		return status.Error(codes.NotFound, search.ErrScopeNotFound.Error())
	default:
		return status.Error(codes.Unavailable, errRPCUnavailable.Error())
	}
}

func rpcError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch status.Code(err) {
	case codes.InvalidArgument:
		return search.ErrInvalidQuery
	case codes.NotFound:
		return search.ErrScopeNotFound
	default:
		return errRPCUnavailable
	}
}

type rpcEmpty struct{}

func rpcMethod[T any](name string, timeout time.Duration, call func(context.Context, Peer, T) (any, error)) grpc.MethodDesc {
	return grpc.MethodDesc{MethodName: name, Handler: func(s any, ctx context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var msg wrapperspb.BytesValue
		var in T
		if decode(&msg) != nil || rpcDecode(&msg, &in) != nil {
			return nil, rpcStatus(errRPCUnavailable)
		}
		out, err := call(ctx, s.(Peer), in)
		if err != nil {
			return nil, rpcStatus(err)
		}
		resp, err := rpcEncode(out, rpcResponseLimit)
		return resp, rpcStatus(err)
	}}
}

func rpcSearch(id string, p Peer, stream grpc.ServerStream) error {
	// Also bound the underlying gRPC send/receive, including a stalled
	// coordinator. The timeout header rounds up on the wire.
	if end, ok := stream.Context().Deadline(); !ok || time.Until(end) > rpcSearchTimeout+time.Second {
		return errRPCUnavailable
	}
	ctx, cancel := context.WithTimeout(stream.Context(), rpcSearchTimeout)
	defer cancel()
	var msg wrapperspb.BytesValue
	var q Query
	if stream.RecvMsg(&msg) != nil || rpcDecode(&msg, &q) != nil || len(q.Targets) == 0 || len(q.Targets) > rpcTargetLimit {
		return errRPCUnavailable
	}
	for _, target := range q.Targets {
		if target.Grant.Owner != id {
			return errRPCUnavailable
		}
	}
	left, count := rpcQueryLimit, 0
	err := p.Search(ctx, q, func(b Batch) error {
		if count >= len(q.Targets) || b.Target.Grant.Owner != id {
			return errRPCUnavailable
		}
		packet, err := rpcEncode(b, min(left, rpcResponseLimit))
		if err != nil {
			return err
		}
		left -= len(packet.Value)
		count++
		return stream.SendMsg(packet)
	})
	if err != nil {
		return err
	}
	if count != len(q.Targets) {
		return errRPCUnavailable
	}
	return ctx.Err()
}

// NewRPCServer returns an unstarted worker server for an isolated listener.
func NewRPCServer(id string, impl Peer, own tls.Certificate, coordinator *x509.Certificate) (*grpc.Server, error) {
	cfg, err := rpcTLS(own, coordinator, "coordinator", true)
	if err != nil || impl == nil || !validID(id, 64) {
		return nil, errors.New("invalid worker RPC configuration")
	}
	leaf, err := x509.ParseCertificate(own.Certificate[0])
	if err != nil || leaf.VerifyHostname(id) != nil {
		return nil, errors.New("worker certificate does not match membership")
	}
	s := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)), grpc.MaxConcurrentStreams(16),
		grpc.MaxRecvMsgSize(rpcRequestLimit), grpc.MaxSendMsgSize(rpcResponseLimit))
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: rpcService,
		HandlerType: (*Peer)(nil),
		Methods: []grpc.MethodDesc{
			rpcMethod("Ping", rpcControlTimeout, func(ctx context.Context, p Peer, _ rpcEmpty) (any, error) {
				return rpcEmpty{}, p.Ping(ctx)
			}),
			rpcMethod("Build", rpcBuildTimeout, func(ctx context.Context, p Peer, in BuildRequest) (any, error) {
				if in.Grant.Owner != id {
					return nil, errRPCUnavailable
				}
				return p.Build(ctx, in)
			}),
			rpcMethod("Drop", rpcControlTimeout, func(ctx context.Context, p Peer, g Grant) (any, error) {
				if g.Owner != id {
					return nil, errRPCUnavailable
				}
				return rpcEmpty{}, p.Drop(ctx, g)
			}),
		},
		Streams: []grpc.StreamDesc{{StreamName: "Search", ServerStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
			return rpcStatus(rpcSearch(id, s.(Peer), stream))
		}}},
	}, impl)
	return s, nil
}

type RPCClient struct {
	conn    *grpc.ClientConn
	payload atomic.Uint64
}

var _ Peer = (*RPCClient)(nil)

// DialRPC connects to one configured identity without proxy discovery,
// client-side load balancing or retries of a lost build attempt.
func DialRPC(addr, id string, own tls.Certificate, worker *x509.Certificate) (*RPCClient, error) {
	return dialRPC(addr, id, own, worker)
}

func dialRPC(addr, id string, own tls.Certificate, worker *x509.Certificate, extra ...grpc.DialOption) (*RPCClient, error) {
	cfg, err := rpcTLS(own, worker, id, false)
	if err != nil {
		return nil, err
	}
	options := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(cfg)),
		grpc.WithNoProxy(), grpc.WithDisableRetry(), grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(rpcRequestLimit), grpc.MaxCallRecvMsgSize(rpcResponseLimit))}
	cc, err := grpc.NewClient("passthrough:///"+addr, append(options, extra...)...)
	if err != nil {
		return nil, err
	}
	return &RPCClient{conn: cc}, nil
}

func (c *RPCClient) Close() error { return c.conn.Close() }

// Bytes counts completed unary payloads and sent/received stream payloads,
// excluding framing, status trailers and transport overhead.
func (c *RPCClient) Bytes() uint64 { return c.payload.Load() }

func (c *RPCClient) invoke(ctx context.Context, name string, timeout time.Duration, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	msg, err := rpcEncode(in, rpcRequestLimit)
	if err != nil {
		return err
	}
	var reply wrapperspb.BytesValue
	if err := c.conn.Invoke(ctx, rpcPrefix+name, msg, &reply); err != nil {
		return rpcError(ctx, err)
	}
	c.payload.Add(uint64(len(msg.Value) + len(reply.Value)))
	return rpcDecode(&reply, out)
}

func (c *RPCClient) Ping(ctx context.Context) error {
	return c.invoke(ctx, "Ping", rpcControlTimeout, rpcEmpty{}, &rpcEmpty{})
}

func (c *RPCClient) Build(ctx context.Context, req BuildRequest) (Publication, error) {
	var out Publication
	if err := c.invoke(ctx, "Build", rpcBuildTimeout, req, &out); err != nil {
		return Publication{}, err
	}
	return out, nil
}

func (c *RPCClient) Drop(ctx context.Context, g Grant) error {
	return c.invoke(ctx, "Drop", rpcControlTimeout, g, &rpcEmpty{})
}

func (c *RPCClient) Search(ctx context.Context, q Query, emit func(Batch) error) error {
	if len(q.Targets) == 0 || len(q.Targets) > rpcTargetLimit || emit == nil {
		return errRPCUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, rpcSearchTimeout)
	defer cancel()
	msg, err := rpcEncode(q, rpcRequestLimit)
	if err != nil {
		return err
	}
	stream, err := c.conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, rpcPrefix+"Search")
	if err != nil {
		return rpcError(ctx, err)
	}
	if err := stream.SendMsg(msg); err != nil {
		return rpcError(ctx, err)
	}
	c.payload.Add(uint64(len(msg.Value)))
	if err := stream.CloseSend(); err != nil {
		return rpcError(ctx, err)
	}
	left := rpcQueryLimit
	for n := 0; ; n++ {
		var reply wrapperspb.BytesValue
		err := stream.RecvMsg(&reply)
		if err == io.EOF && n == len(q.Targets) {
			return ctx.Err()
		}
		if err != nil {
			return rpcError(ctx, err)
		}
		c.payload.Add(uint64(len(reply.Value)))
		left -= len(reply.Value)
		var b Batch
		if left < 0 || n >= len(q.Targets) || rpcDecode(&reply, &b) != nil {
			return errRPCUnavailable
		}
		if err := emit(b); err != nil {
			return err
		}
	}
}
