//go:build linux && phebs_p6_full

package p6a

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	fullProtocol = "phebs-full-v1"
	fullFrame    = 512 << 10
	fullMaxInput = 128 << 20
	fullTTL      = 120 * time.Second
	fullPhase    = 90 * time.Minute
)

type fullEndpoint struct {
	Host, IP, Addr, Mode string
	Credential           rpcCredentials
	Binary, Tags         string
}

func fullWrite(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func fullRead(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func fullToken() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(id[:])
}
func fullEnv(t testing.TB, key string) string {
	t.Helper()
	v := os.Getenv("PHEBS127_" + key)
	if v == "" {
		t.Skip("requires explicit PHEBS127_" + key)
	}
	return v
}

// One test-only credential pair per worker per mode. The control machine
// provisions each worker's own leaf and its peer's public pin via SSH.
func TestFullCredentials(t *testing.T) {
	root := fullEnv(t, "SEED")
	var peers []fullEndpoint
	must(t, fullRead(filepath.Join(root, "targets.json"), &peers))
	if len(peers) != 2 || peers[0].Host == peers[1].Host || peers[0].IP == peers[1].IP {
		t.Fatal("two distinct hosts required")
	}
	exe, err := os.Executable()
	must(t, err)
	tags := fileHash(t, filepath.Join(filepath.Dir(exe), "universal-ctags"))
	hash := fileHash(t, exe)
	for i, p := range peers {
		if !net.ParseIP(p.IP).IsPrivate() || !validID(p.Host, 32) || (p.Mode != "continuous" && p.Mode != "restart") {
			t.Fatal("invalid remote endpoint")
		}
		c, w := credentialsFor(t, p.Host, 6*time.Hour)
		p.Binary, p.Tags = hash, tags
		p.Credential = w
		must(t, fullWrite(filepath.Join(root, p.Host+".json"), p))
		p.Credential = c
		peers[i] = p
	}
	must(t, fullWrite(filepath.Join(root, "clients.json"), peers))
}

type fullRequest struct {
	Op, Lease, Repo, Commit, Previous, Changed, Expression string
	Paths                                                  []string
	Limit                                                  int
	Shard                                                  fullShard
	Receipts                                               []fullReceipt
}
type fullResponse struct {
	Lease, Host, Protocol, Binary, Tags  string
	Receipt                              fullReceipt
	Receipts                             []fullReceipt
	Matches                              fullMatches
	Bytes, Disk, CPUUS, Peak, TransferNS int64
	Error                                string
}
type fullServer struct {
	cfg         fullEndpoint
	root, lease string
	worker      *fullWorker
	expires     atomic.Int64
	mutation    sync.Mutex
	done        chan int
}

// A fixed-size header and an independent digest for each bounded frame
// precede the whole-input digest check carried by the inventory.
func fullSend(w io.Writer, r io.Reader, size int64) error {
	if size <= 0 || size > fullMaxInput {
		return errors.New("input outside transfer bound")
	}
	buf := make([]byte, fullFrame)
	for size > 0 {
		chunk := buf[:min(int64(len(buf)), size)]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return err
		}
		sum := sha256.Sum256(chunk)
		if _, err := w.Write(sum[:]); err != nil {
			return err
		}
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		size -= int64(len(chunk))
	}
	return nil
}
func fullReceive(ctx context.Context, r io.Reader, dst io.Writer, in fullShard) error {
	if in.Bytes <= 0 || in.Bytes > fullMaxInput {
		return errors.New("invalid size")
	}
	digest := sha256.New()
	buf := make([]byte, fullFrame)
	var want [32]byte
	for left := in.Bytes; left > 0; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b := buf[:min(int64(len(buf)), left)]
		if _, err := io.ReadFull(r, want[:]); err != nil {
			return err
		}
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if sha256.Sum256(b) != want {
			return errors.New("chunk mismatch")
		}
		_, _ = digest.Write(b)
		if _, err := dst.Write(b); err != nil {
			return err
		}
		left -= int64(len(b))
	}
	if hex.EncodeToString(digest.Sum(nil)) != in.Digest {
		return errors.New("inventory mismatch")
	}
	var extra [1]byte
	if n, err := r.Read(extra[:]); n != 0 || err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
func fullResource(root string, out *fullResponse) error {
	cg, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	base := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(strings.TrimSpace(string(cg)), "0::"))
	stat, err := os.ReadFile(filepath.Join(base, "cpu.stat"))
	if err != nil {
		return err
	}
	if _, err = fmt.Sscanf(string(stat), "usage_usec %d", &out.CPUUS); err != nil {
		return err
	}
	peak, err := os.ReadFile(filepath.Join(base, "memory.peak"))
	if err != nil {
		return err
	}
	if _, err = fmt.Sscanf(string(peak), "%d", &out.Peak); err != nil {
		return err
	}
	seen := map[uint64]bool{}
	return fullDisk(root, seen, &out.Disk)
}

func (s *fullServer) execute(ctx context.Context, q fullRequest, r io.Reader, out *fullResponse) error {
	if q.Op == "hello" {
		out.Host = s.cfg.Host
		out.Protocol = fullProtocol
		out.Binary = s.cfg.Binary
		out.Tags = s.cfg.Tags
		return nil
	}
	if q.Lease != s.lease || time.Now().UnixNano() > s.expires.Load() {
		return errors.New("expired worker grant")
	}
	if q.Op == "renew" {
		s.expires.Store(time.Now().Add(fullTTL).UnixNano())
		return nil
	}
	if q.Op == "query" {
		m, err := s.worker.query(ctx, q.Commit, q.Expression, q.Paths, q.Limit)
		if time.Now().UnixNano() > s.expires.Load() {
			return errors.New("expired worker grant")
		}
		if err == nil {
			out.Matches = m
		}
		return err
	}
	s.mutation.Lock()
	defer s.mutation.Unlock()
	var err error
	switch q.Op {
	case "build", "interrupt":
		started := time.Now()
		f, e := os.CreateTemp(s.root, "stage-")
		if e != nil {
			return e
		}
		defer func() { _ = os.Remove(f.Name()) }()
		err = fullReceive(ctx, r, f, q.Shard)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		out.Bytes = q.Shard.Bytes
		out.TransferNS = time.Since(started).Nanoseconds()
		w := s.worker
		if q.Op == "interrupt" {
			// A failed speculative build must not mutate the published root.
			shadow, e := newFullWorker(filepath.Join(s.root, "interrupted"))
			if e != nil {
				return e
			}
			w = shadow
			fmt.Fprintf(os.Stderr, "fault build entered shard=%d input=%s\n", q.Shard.ID, q.Shard.Digest)
			timer := time.AfterFunc(100*time.Millisecond, func() { os.Exit(77) })
			defer timer.Stop()
		}
		out.Receipt, err = w.build(ctx, q.Shard, f.Name(), q.Repo, q.Commit)
	case "prepare":
		out.Receipts, err = s.worker.prepare(ctx, q.Repo, q.Commit, q.Previous, q.Changed, q.Receipts)
	case "restore":
		err = s.worker.restore(ctx, q.Repo, q.Commit, q.Receipts)
	case "retire":
		err = s.worker.retire(q.Commit)
	case "stats":
		err = fullResource(s.root, out)
	case "restart", "stop":
		code := 0
		if q.Op == "restart" {
			code = 77
		}
		select {
		case s.done <- code:
		default:
			return unavailable
		}
	default:
		return errors.New("unknown full operation")
	}
	if time.Now().UnixNano() > s.expires.Load() {
		return errors.New("expired worker grant")
	}
	return err
}

func (s *fullServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/"+fullProtocol {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()
	var q fullRequest
	var size uint32
	body := http.MaxBytesReader(w, r.Body, fullMaxInput+2*fullFrame)
	if binary.Read(body, binary.BigEndian, &size) != nil || size == 0 || size > fullFrame {
		http.Error(w, "header length", 400)
		return
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(body, data); err != nil || json.Unmarshal(data, &q) != nil {
		http.Error(w, "header", 400)
		return
	}
	out := fullResponse{Lease: s.lease}
	if err := s.execute(ctx, q, body, &out); err != nil {
		out.Error = err.Error()
		fmt.Fprintf(os.Stderr, "op=%s error=%v\n", q.Op, err)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func TestFullServe(t *testing.T) {
	root := fullEnv(t, "WORKER")
	var p fullEndpoint
	must(t, fullRead(filepath.Join(root, "worker.json"), &p))
	host, err := os.Hostname()
	must(t, err)
	exe, err := os.Executable()
	must(t, err)
	if host != p.Host || host != p.Credential.ID || p.Binary != fileHash(t, exe) || p.Tags != fileHash(t, filepath.Join(filepath.Dir(exe), "universal-ctags")) || !net.ParseIP(p.IP).IsPrivate() {
		t.Fatal("incompatible worker")
	}
	pair, pin := p.Credential.pair(t)
	cfg, err := rpcTLS(pair, pin, "coordinator", true)
	must(t, err)
	if p.Addr == "" {
		p.Addr = net.JoinHostPort(p.IP, "0")
	}
	ip, _, err := net.SplitHostPort(p.Addr)
	must(t, err)
	if ip != p.IP {
		t.Fatal("binding changed")
	}
	l, err := net.Listen("tcp4", p.Addr)
	must(t, err)
	p.Addr = l.Addr().String()
	must(t, fullWrite(filepath.Join(root, "worker.json"), p))
	w, err := newFullWorker(filepath.Join(root, "shards"))
	must(t, err)
	s := &fullServer{cfg: p, root: root, lease: fullToken(), worker: w, done: make(chan int, 1)}
	s.expires.Store(time.Now().Add(10 * time.Minute).UnixNano())
	server := http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, ReadTimeout: 21 * time.Minute, WriteTimeout: 22 * time.Minute, MaxHeaderBytes: 8192}
	failure := make(chan error, 1)
	go func() { failure <- server.Serve(tls.NewListener(l, cfg)) }()
	must(t, fullWrite(filepath.Join(root, "addr.json"), map[string]string{"Host": p.Host, "Addr": p.Addr}))
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	code := -1
	for code < 0 {
		select {
		case code = <-s.done:
		case err := <-failure:
			t.Fatal(err)
		case <-tick.C:
			if time.Now().UnixNano() > s.expires.Load() {
				code = 78
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	must(t, server.Shutdown(ctx))
	_ = w.close()
	if code != 0 {
		os.Exit(code)
	}
}

type fullPeer struct {
	p             fullEndpoint
	client        *http.Client
	mu            sync.RWMutex
	token         string
	wire, payload atomic.Uint64
}

func openFullPeer(t testing.TB, p fullEndpoint) *fullPeer {
	t.Helper()
	pair, pin := p.Credential.pair(t)
	cfg, err := rpcTLS(pair, pin, p.Host, false)
	must(t, err)
	v := &fullPeer{p: p}
	tr := &http.Transport{TLSClientConfig: cfg, MaxConnsPerHost: 8, MaxIdleConnsPerHost: 8, MaxResponseHeaderBytes: 8192, ResponseHeaderTimeout: 20 * time.Minute,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != p.Addr {
				return nil, unavailable
			}
			conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", addr)
			if err != nil {
				return nil, err
			}
			return wireConn{conn, &v.wire}, nil
		}}
	v.client = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return unavailable }}
	t.Cleanup(tr.CloseIdleConnections)
	return v
}
func (v *fullPeer) grant() string { v.mu.RLock(); defer v.mu.RUnlock(); return v.token }
func (v *fullPeer) rpc(ctx context.Context, q fullRequest) (out fullResponse, err error) {
	if q.Lease == "" {
		q.Lease = v.grant()
	}
	header, err := json.Marshal(q)
	if err != nil || len(header) > fullFrame {
		return out, errors.New("rpc frame")
	}
	var head bytes.Buffer
	_ = binary.Write(&head, binary.BigEndian, uint32(len(header)))
	head.Write(header)
	size := int64(head.Len())
	var body io.Reader = &head
	var sent chan error
	if q.Op == "build" || q.Op == "interrupt" {
		f, e := os.Open(q.Shard.Path)
		if e != nil {
			return out, e
		}
		rd, wr := io.Pipe()
		sent = make(chan error, 1)
		go func() {
			e := fullSend(wr, f, q.Shard.Bytes)
			_ = f.Close()
			_ = wr.CloseWithError(e)
			sent <- e
		}()
		defer func() {
			_ = rd.Close()
			if e := <-sent; err == nil {
				err = e
			}
		}()
		body = io.MultiReader(&head, rd)
		size += q.Shard.Bytes + 32*((q.Shard.Bytes+fullFrame-1)/fullFrame)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+v.p.Addr+"/"+fullProtocol, body)
	if err != nil {
		return out, err
	}
	req.ContentLength = size
	resp, err := v.client.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	v.payload.Add(uint64(size) + uint64(len(reply)))
	if err != nil || resp.StatusCode != 200 || len(reply) >= 4<<20 {
		return out, unavailable
	}
	if err = json.Unmarshal(reply, &out); err != nil {
		return out, err
	}
	if out.Error != "" {
		return out, fmt.Errorf("%s %s: %s", v.p.Host, q.Op, out.Error)
	}
	if q.Op != "hello" && (q.Lease != out.Lease || q.Lease != v.grant()) {
		return out, errors.New("fenced response")
	}
	return out, nil
}
func (v *fullPeer) enroll(ctx context.Context) error {
	old := v.grant()
	for {
		out, err := v.rpc(ctx, fullRequest{Op: "hello"})
		if err == nil && out.Lease != "" && out.Lease != old {
			if out.Host != v.p.Host || out.Protocol != fullProtocol || out.Binary != v.p.Binary || out.Tags != v.p.Tags {
				return errors.New("incompatible worker")
			}
			if old != "" {
				rejected, e := v.rpc(ctx, fullRequest{Op: "renew", Lease: old})
				if e == nil || rejected.Error != "expired worker grant" {
					return errors.New("unfenced rejoin")
				}
			}
			v.mu.Lock()
			v.token = out.Lease
			v.mu.Unlock()
			_, err = v.rpc(ctx, fullRequest{Op: "renew"})
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func fullDisk(root string, seen map[uint64]bool, n *int64) error {
	return filepath.Walk(root, func(_ string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			ino := fi.Sys().(*syscall.Stat_t).Ino
			if !seen[ino] {
				*n += fi.Size()
				seen[ino] = true
			}
		}
		return nil
	})
}

func TestFullTransferIntegrity(t *testing.T) {
	data := bytes.Repeat([]byte{7}, fullFrame+1)
	var b bytes.Buffer
	must(t, fullSend(&b, bytes.NewReader(data), int64(len(data))))
	in := fullShard{Bytes: int64(len(data)), Digest: fmt.Sprintf("%x", sha256.Sum256(data))}
	payload := b.Bytes()
	must(t, fullReceive(t.Context(), bytes.NewReader(payload), io.Discard, in))
	for _, bad := range [][]byte{payload[:len(payload)-1], append(bytes.Clone(payload), 0), append([]byte{payload[0] ^ 1}, payload[1:]...)} {
		if fullReceive(t.Context(), bytes.NewReader(bad), io.Discard, in) == nil {
			t.Fatal("bad transfer accepted")
		}
	}
	in.Digest = ""
	if fullReceive(t.Context(), bytes.NewReader(payload), io.Discard, in) == nil {
		t.Fatal("unknown page accepted")
	}
}
