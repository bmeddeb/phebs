package p6a

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Count both directions underneath TLS, excluding IP/TCP headers, retries
// below the socket, and the separate SSH management and Git transfers.
type wireConn struct {
	net.Conn
	count *atomic.Uint64
}

func (c wireConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.count.Add(uint64(n))
	return n, err
}

func (c wireConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.count.Add(uint64(n))
	return n, err
}

func (p *processPeer) WireBytes() uint64 { return p.wire.Load() }

func (p *processPeer) connect(t testing.TB, c rpcCredentials, addr string) {
	t.Helper()
	cert, peer := c.pair(t)
	client, err := dialRPC(addr, c.ID, cert, peer, grpc.WithContextDialer(func(ctx context.Context, target string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", target)
		if err != nil {
			return nil, err
		}
		return wireConn{conn, &p.wire}, nil
	}))
	must(t, err)
	p.RPCClient = client
	t.Cleanup(func() { _ = client.Close() })
}

type hostEndpoint struct{ Host, IP, Socket string }
type hostStats struct {
	ScopeCPU  int64 `json:"scope_cpu_us"`
	ScopePeak int64 `json:"scope_peak_bytes"`
	Disk, RSS int64
	PeakDisk  int64 `json:"peak_disk"`
	CPU       int64 `json:"cpu_ns"`
}
type remoteControl struct {
	conn    net.Conn
	decoder *json.Decoder
	host    hostEndpoint
	origins map[string]string
	stats   hostStats
	stopped bool
}

// Each private control socket is forwarded over SSH to one fixed launcher.
// No worker login keys, database parameters or arbitrary commands pass here.
func (r *remoteControl) request(data any, out any) error {
	if err := r.conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	if data != nil {
		if err := json.NewEncoder(r.conn).Encode(data); err != nil {
			return err
		}
	}
	return r.decoder.Decode(out)
}

func (p *processPeer) Disk(t testing.TB) int64 {
	t.Helper()
	r := p.remote
	if r == nil {
		return disk(t, filepath.Join(p.root, "p6a-indexes"))
	}
	if r.stopped {
		return r.stats.Disk
	}
	var stats hostStats
	must(t, r.request(map[string]string{"op": "disk"}, &stats))
	return stats.Disk
}

func refreshOrigins(t testing.TB, workers map[string]*processPeer) {
	t.Helper()
	for _, w := range workers {
		if w.remote != nil {
			w.remote.stage(t)
		}
	}
}

// The monorepo is never a worker origin. Only the independent companion
// and the bounded whole-repository fixtures can use this control path.
func (r *remoteControl) stage(t testing.TB) {
	t.Helper()
	start := time.Now()
	// Only these two source sets are supported. Fail before opening Git
	// if a partitioned run accidentally includes the full source mirror.
	companionOnly := len(r.origins) == 1 && r.origins["example.org/p6/r1"] != ""
	if len(r.origins) != 8 && !companionOnly {
		t.Fatal("unexpected whole-repository origin set")
	}
	var sources []map[string]any
	var size int64
	for _, repo := range slices.Sorted(maps.Keys(r.origins)) {
		suffix, valid := strings.CutPrefix(repo, "example.org/p6/r")
		if !valid || len(suffix) != 1 || suffix[0] < '0' || suffix[0] > '7' {
			t.Fatal("unrecognized fixture")
		}
		u, err := url.Parse(r.origins[repo])
		must(t, err)
		if u.Scheme != "file" || u.Host != "" || !filepath.IsAbs(u.Path) {
			t.Fatal("expected a local fixture")
		}
		dir := u.Path
		head := gitFixture(t, dir, "rev-parse", "HEAD")
		if suffix == "0" && gitFixture(t, dir, "ls-tree", "-r", "--name-only", head) != "000.txt\n001.txt" {
			t.Fatal("refusing to stage monorepo")
		}
		stable := gitFixture(t, dir, "rev-parse", "refs/tags/stable")
		cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "bundle", "create", "-", "HEAD", "refs/heads/main", "refs/tags/stable")
		pack, err := cmd.Output()
		must(t, err)
		size += int64(len(pack))
		sources = append(sources, map[string]any{"repo": repo, "head": head, "stable": stable, "pack": pack})
	}
	var receipt struct{ Bytes, Disk int64 }
	must(t, r.request(map[string]any{"op": "stage", "sources": sources}, &receipt))
	if size == 0 || receipt.Bytes != size || receipt.Disk <= 0 {
		t.Fatal("incomplete Git staging")
	}
	t.Logf("host=%s verified_origins=%d git_bundle_bytes=%d origin_disk=%d git_stage=%s", r.host.Host, len(sources), size, receipt.Disk, time.Since(start))
}

func fileHash(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer func() { _ = f.Close() }()
	h := sha256.New()
	_, err = io.Copy(h, f)
	must(t, err)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func endpoint(t testing.TB, path, id string) hostEndpoint {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	var hosts map[string]hostEndpoint
	must(t, json.Unmarshal(data, &hosts))
	a, b := hosts["alpha"], hosts["beta"]
	if len(hosts) != 2 || a.Host == b.Host || a.Socket == b.Socket || net.ParseIP(a.IP).Equal(net.ParseIP(b.IP)) {
		t.Fatal("need two distinct remote workers")
	}
	h := hosts[id]
	local, err := os.Hostname()
	must(t, err)
	if h.Host == "" || h.Host == local || !filepath.IsAbs(h.Socket) || !net.ParseIP(h.IP).IsPrivate() || net.ParseIP(h.IP).To4() == nil {
		t.Fatal("invalid worker endpoint")
	}
	return h
}

func startRemote(t testing.TB, path, id, root, binary string, origins map[string]string) *processPeer {
	t.Helper()
	h := endpoint(t, path, id)
	conn, err := net.DialTimeout("unix", h.Socket, 5*time.Second)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	r := &remoteControl{host: h, conn: conn, decoder: json.NewDecoder(conn), origins: origins}
	var hello struct {
		Host, IP string
		Digests  map[string]string
	}
	must(t, r.request(nil, &hello))
	exe, err := os.Executable()
	must(t, err)
	tags, err := exec.LookPath("universal-ctags")
	must(t, err)
	expected := map[string]string{"p6.test": fileHash(t, exe), "zoekt-git-index": fileHash(t, binary), "universal-ctags": fileHash(t, tags)}
	if hello.Host != h.Host || hello.IP != h.IP || !maps.Equal(hello.Digests, expected) {
		t.Fatalf("incompatible worker %s at %s", hello.Host, hello.IP)
	}
	r.stage(t)
	coordinator, worker := newRPCCredentials(t, id)
	var reply struct{ Addr, Service string }
	must(t, r.request(map[string]any{"op": "start", "id": id, "worker": worker, "root": fmt.Sprintf("%x", sha256.Sum256([]byte(root)))}, &reply))
	p := &processPeer{remote: r}
	p.stop = sync.OnceFunc(func() {
		if err := r.request(map[string]string{"op": "stop"}, &r.stats); err != nil {
			t.Errorf("stop %s: %v", h.Host, err)
		}
		r.stopped = true
		_ = conn.Close()
		t.Logf("host=%s stopped_cpu=%s peak_rss=%d sampled_peak_disk=%d scope_cpu_us=%d scope_peak_bytes=%d", h.Host, time.Duration(r.stats.CPU), r.stats.RSS, r.stats.PeakDisk, r.stats.ScopeCPU, r.stats.ScopePeak)
	})
	t.Cleanup(p.Stop)
	ip, _, err := net.SplitHostPort(reply.Addr)
	if err != nil || ip != h.IP || reply.Service != rpcService {
		t.Fatal("worker endpoint or service mismatch")
	}
	p.connect(t, coordinator, reply.Addr)
	must(t, p.Ping(t.Context()))
	checkRemoteIdentity(t, p, coordinator, reply.Addr)
	t.Logf("worker=%s host=%s addr=%s service=%s digests=%v pin_and_version_rejections=pass", id, h.Host, reply.Addr, reply.Service, expected)
	return p
}

// Prove that a different key with the same advertised name cannot read,
// and an authenticated client cannot call an obsolete service contract.
func checkRemoteIdentity(t testing.TB, p *processPeer, good rpcCredentials, addr string) {
	t.Helper()
	unknown, _ := newRPCCredentials(t, good.ID)
	badClient, badServer := good, good
	badClient.Cert, badClient.Key = unknown.Cert, unknown.Key
	badServer.Peer = unknown.Peer
	for _, bad := range []rpcCredentials{badClient, badServer} {
		client := bad.dial(t, addr)
		err := client.Ping(t.Context())
		_ = client.Close()
		if err != errRPCUnavailable {
			t.Fatalf("unexpected identity result: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), rpcControlTimeout)
	defer cancel()
	msg := wrapperspb.Bytes([]byte("{}"))
	if err := p.conn.Invoke(ctx, "/phebs.p6a.v1.Worker/Ping", msg, &wrapperspb.BytesValue{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("wrong-version RPC: %v", err)
	}
	must(t, p.Ping(t.Context()))
}
