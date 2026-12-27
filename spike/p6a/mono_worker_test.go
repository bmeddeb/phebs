package p6a

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/focusedindex"
)

func init() {
	monoChildPath, _ = os.Executable()
}

// TestMonoShardChild runs the pinned Zoekt builder out of process. Its only
// inputs are the authenticated bucket bytes on stdin and a private empty
// working directory. FD 3 returns the expected checksums to the worker.
func TestMonoShardChild(t *testing.T) {
	if os.Getenv("PHEBS_P6B_BUILD") != "1" {
		t.Skip("partition builder child")
	}
	var in monoInput
	must(t, json.NewDecoder(io.LimitReader(os.Stdin, rpcRequestLimit)).Decode(&in))
	must(t, validateMonoInput(in))
	opts := monoOptions(in)
	builder, err := index.NewBuilder(opts)
	must(t, err)
	defer func() { _ = builder.Finish() }()
	for _, doc := range monoDocuments(in) {
		must(t, builder.Add(doc))
	}
	must(t, builder.Finish())
	entries, err := os.ReadDir(opts.IndexDir)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != monoShardName() {
		t.Fatal("unexpected bucket files")
	}
	path := filepath.Join(opts.IndexDir, monoShardName())
	digest, size, err := focusedindex.DigestRegularFileContext(t.Context(), path)
	must(t, err)
	repositories, meta, err := index.ReadMetadataPath(path)
	must(t, err)
	result := os.NewFile(3, "result")
	must(t, json.NewEncoder(result).Encode(monoBuildOutput{
		ContentDigest: digest, Bytes: size, MetadataDigest: monoHash("phebs-partition-metadata-v1", []any{repositories, meta}),
	}))
	must(t, result.Close())
}

func TestMonoWorker(t *testing.T) {
	ctx := t.Context()
	f := makeCorpus(t, 1)
	f.advance(t, 0)
	s := f.sources[0]
	plan, err := planMono(ctx, t.TempDir(), f.origins[s.Repo], s, 4)
	must(t, err)
	w, err := NewWorker("alpha", t.TempDir(), "/unused", nil)
	must(t, err)
	t.Cleanup(func() { must(t, w.Close()) })
	b := plan.Buckets[monoBucket("000.txt", 4)]
	g := Grant{Repo: monoKey(s.Repo, b.Index), Epoch: 1, Incarnation: "first", Lease: "first", Owner: "alpha"}
	req := BuildRequest{Source: b.Source, Grant: g, Partition: &b}
	bad := req
	bad.Source.Head = "other"
	if _, err := w.Build(ctx, bad); err == nil {
		t.Fatal("wrong source accepted")
	}
	bad = req
	bad.Grant.Repo = monoKey(s.Repo, (b.Index+1)%4)
	if _, err := w.Build(ctx, bad); err == nil {
		t.Fatal("wrong bucket accepted")
	}
	p, err := w.Build(ctx, req)
	must(t, err)
	must(t, validateMonoReceipt(p, b))
	if p.Partition == nil || p.Partition.BuildNanos <= 0 || p.Partition.VerifyNanos <= 0 || p.Partition.ReadyNanos <= 0 {
		t.Fatalf("missing worker metrics %+v", p.Partition)
	}
	read := func(pub Publication, expr, commit string, want int) {
		t.Helper()
		n := 0
		err := w.Search(ctx, Query{Targets: []Publication{pub}, Expression: expr}, func(got Batch) error {
			n++
			if len(got.Result.Files) != want {
				t.Fatalf("unexpected %s results %+v", expr, got)
			}
			for _, f := range got.Result.Files {
				if f.Repo != s.Repo || f.Ref != commit || f.Path != "000.txt" {
					t.Fatalf("bad citation %+v", f)
				}
			}
			return nil
		})
		if want < 0 {
			if err == nil || n != 0 {
				t.Fatalf("corrupt shard returned %d batches, %v", n, err)
			}
		} else if err != nil || n != 1 {
			t.Fatalf("%s: expected one acknowledgement, got %d, %v", expr, n, err)
		}
	}
	read(p, "updatedToken", s.Head, 1)
	read(p, "initialToken rev:stable", s.Commits["stable"], 1)
	read(p, "initialToken", s.Head, 0)
	again, err := w.Build(ctx, req)
	must(t, err)
	again.Partition.MetadataDigest = "wrong"
	again.Partition.SymbolCounts[0]++
	if validateMonoReceipt(again, b) == nil {
		t.Fatal("invalid receipt accepted")
	}
	read(again, "updatedToken", s.Head, -1)
	read(p, "updatedToken", s.Head, 1)
	a := w.attempts[g]
	path := a.mono.path
	for _, badOutput := range []monoBuildOutput{
		{ContentDigest: p.Partition.ContentDigest, MetadataDigest: p.Partition.ContentDigest, Bytes: p.Bytes},
		{ContentDigest: p.Partition.MetadataDigest, MetadataDigest: p.Partition.MetadataDigest, Bytes: p.Bytes},
	} {
		check := monoReader{path: path}
		if file, err := check.verify(b, badOutput); err == nil {
			file.Close()
			t.Fatal("mapped an unverified partition")
		}
	}
	must(t, os.WriteFile(path+".meta", []byte("{}"), 0600))
	read(p, "updatedToken", s.Head, -1)
	must(t, os.Remove(path+".meta"))
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, os.Rename(path, path+".old"))
	must(t, os.WriteFile(path, data, 0600))
	read(p, "updatedToken", s.Head, -1)
	if _, err := w.Build(ctx, req); err == nil {
		t.Fatal("replayed corrupt publication")
	}
	must(t, w.Drop(ctx, g))
	if _, err := os.Stat(a.dir); !os.IsNotExist(err) {
		t.Fatalf("retired grant retained: %v", err)
	}
	if _, err := w.Build(ctx, req); err == nil {
		t.Fatal("retired grant resurrected")
	}
	for _, empty := range plan.Buckets {
		if len(empty.Entries) > 0 {
			continue
		}
		g.Repo = monoKey(s.Repo, empty.Index)
		pub, err := w.Build(ctx, BuildRequest{Grant: g, Source: empty.Source, Partition: &empty})
		must(t, err)
		read(pub, "updatedToken", s.Head, 0)
		return
	}
	t.Fatal("fixture has no empty bucket")
}
