package p6a

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/search"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// A test subprocess receives only its own ephemeral signing key and the
// opposite public certificate. No test private key belongs in a report.
type rpcCredentials struct {
	ID              string
	Cert, Key, Peer []byte
}

func newRPCCredentials(t testing.TB, id string) (coordinator, worker rpcCredentials) {
	return credentialsFor(t, id, time.Hour)
}

func credentialsFor(t testing.TB, id string, lifetime time.Duration) (coordinator, worker rpcCredentials) {
	t.Helper()
	cert := func(name string, usage x509.ExtKeyUsage) rpcCredentials {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{
			Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(lifetime),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		}
		der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
		if err != nil {
			t.Fatal(err)
		}
		return rpcCredentials{ID: id, Cert: der, Key: private}
	}
	coordinator = cert("coordinator", x509.ExtKeyUsageClientAuth)
	worker = cert(id, x509.ExtKeyUsageServerAuth)
	coordinator.Peer, worker.Peer = worker.Cert, coordinator.Cert
	return coordinator, worker
}

func (c rpcCredentials) pair(t testing.TB) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	peer, err := x509.ParseCertificate(c.Peer)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{c.Cert}, PrivateKey: ed25519.PrivateKey(c.Key)}, peer
}

func (c rpcCredentials) dial(t testing.TB, addr string) *RPCClient {
	t.Helper()
	cert, peer := c.pair(t)
	client, err := DialRPC(addr, c.ID, cert, peer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func (c rpcCredentials) server(t testing.TB, p Peer) *grpc.Server {
	t.Helper()
	cert, peer := c.pair(t)
	server, err := NewRPCServer(c.ID, p, cert, peer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	return server
}

type loopbackPeer struct {
	*RPCClient
	server *grpc.Server
}

func (p *loopbackPeer) Stop() { p.server.Stop() }

func startPeer(t testing.TB, id string, p Peer) *loopbackPeer {
	t.Helper()
	client, worker := newRPCCredentials(t, id)
	return startRPC(t, client, worker, p)
}

func startRPC(t testing.TB, client, worker rpcCredentials, p Peer) *loopbackPeer {
	t.Helper()
	s := worker.server(t, p)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	t.Cleanup(func() {
		s.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
	})
	return &loopbackPeer{RPCClient: client.dial(t, l.Addr().String()), server: s}
}

type rpcTestPeer struct {
	query func(context.Context, Query, func(Batch) error) error
}

func (rpcTestPeer) Ping(context.Context) error        { return nil }
func (rpcTestPeer) Drop(context.Context, Grant) error { return nil }
func (rpcTestPeer) Build(_ context.Context, in BuildRequest) (Publication, error) {
	return Publication{Grant: in.Grant, Head: in.Source.Head}, nil
}
func (p rpcTestPeer) Search(ctx context.Context, q Query, emit func(Batch) error) error {
	return p.query(ctx, q, emit)
}

func TestRPCMutualIdentity(t *testing.T) {
	ctx := t.Context()
	good, worker := newRPCCredentials(t, "alpha")
	if err := startRPC(t, good, worker, rpcTestPeer{}).Ping(ctx); err != nil {
		t.Fatal(err)
	}
	other, _ := newRPCCredentials(t, "alpha")
	for _, side := range []string{"coordinator", "worker"} {
		t.Run(side, func(t *testing.T) {
			bad := good
			if side == "coordinator" {
				bad.Cert, bad.Key = other.Cert, other.Key
			} else {
				bad.Peer = other.Peer
			}
			if err := startRPC(t, bad, worker, rpcTestPeer{}).Ping(t.Context()); !errors.Is(err, errRPCUnavailable) {
				t.Fatalf("wrong %s key with matching name: %v", side, err)
			}
		})
	}
	cert, peer := good.pair(t)
	if _, err := DialRPC("127.0.0.1:1", "beta", cert, peer); err == nil {
		t.Fatal("accepted another worker name")
	}
	cert, peer = worker.pair(t)
	if _, err := NewRPCServer("beta", rpcTestPeer{}, cert, peer); err == nil {
		t.Fatal("served under another worker name")
	}
}

func TestRPCFrames(t *testing.T) {
	p := startPeer(t, "alpha", rpcTestPeer{query: func(_ context.Context, q Query, emit func(Batch) error) error {
		switch q.Expression {
		case "invalid":
			return fmt.Errorf("internal detail: %w", search.ErrInvalidQuery)
		case "hidden":
			return fmt.Errorf("internal detail: %w", search.ErrScopeNotFound)
		case "private":
			return errors.New("internal detail")
		case "incomplete":
			return nil
		}
		for _, target := range q.Targets {
			if err := emit(Batch{Target: target}); err != nil {
				return err
			}
		}
		return nil
	}})
	ctx := t.Context()
	g := Grant{Repo: "repo", Owner: "alpha", Epoch: 1}
	pub, err := p.Build(ctx, BuildRequest{Grant: g, Source: Source{Head: "revision"}})
	if err != nil || pub.Grant != g || pub.Head != "revision" {
		t.Fatalf("publication %v: %v", pub, err)
	}
	if err := p.Drop(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := p.Drop(ctx, Grant{Owner: "beta"}); err == nil {
		t.Fatal("wrong owner")
	}
	if p.Bytes() == 0 {
		t.Fatal("missing RPC byte count")
	}
	q := Query{Targets: []Publication{pub}}
	for _, tc := range []struct {
		expr string
		want error
	}{
		{"ok", nil}, {"invalid", search.ErrInvalidQuery}, {"hidden", search.ErrScopeNotFound},
		{"private", errRPCUnavailable}, {"incomplete", errRPCUnavailable},
		{strings.Repeat("a", rpcRequestLimit), errRPCUnavailable},
	} {
		q.Expression = tc.expr
		count := 0
		err := p.Search(ctx, q, func(b Batch) error { count++; return nil })
		if err != tc.want || (err == nil) != (count == 1) {
			t.Fatalf("query length %d: got %v, batches %d, want %v", len(tc.expr), err, count, tc.want)
		}
	}
	for _, bad := range []string{"null", "{}{}", "{\"futureVersion\":2}"} {
		if rpcDecode(wrapperspb.Bytes([]byte(bad)), &Query{}) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRPCStreamInterrupted(t *testing.T) {
	for _, action := range []string{"stop", "cancel"} {
		t.Run(action, func(t *testing.T) {
			done := make(chan struct{})
			p := startPeer(t, "alpha", rpcTestPeer{query: func(ctx context.Context, q Query, emit func(Batch) error) error {
				defer close(done)
				if err := emit(Batch{Target: q.Targets[0]}); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}})
			canceled := errors.New("client callback stopped")
			q := Query{Targets: []Publication{{Grant: Grant{Owner: "alpha"}}}}
			err := p.Search(t.Context(), q, func(Batch) error {
				if action == "stop" {
					p.Stop()
					return nil
				}
				return canceled
			})
			if err == nil || (action == "cancel" && err != canceled) {
				t.Fatalf("interruption returned %v", err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("worker still waiting")
			}
		})
	}
}
