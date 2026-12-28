//go:build linux && phebs_p6_full

package p6a

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sourcegraph/zoekt/index"

	"github.com/bmeddeb/phebs/internal/gitobj"
	"github.com/bmeddeb/phebs/internal/repopath"
)

// The PHEBS-127 probe accepts only the physical history in spike/t421/plan-v4.json.
// It is deliberately separate from the production admission and small spike limits.
const (
	fullChangedPath  = "structural/cells/b000/c00000/f000.go"
	fullSourcePolicy = "t421-v4-zoekt-100m-2m-20k-head-v1"
	fullFileCount    = 2_031_604
	fullContentSize  = 9_232_703_542
	fullMaxUnique    = 32_117
	fullMaxFile      = 2 << 20
	fullMaxPage      = 48 << 20
	fullMaxDocs      = 100_000
	fullColdPages    = 89
	fullMaxShards    = fullColdPages + 2
	fullShardLimit   = 100 << 20
)

var fullHistory = [...]struct {
	commit, tree, digest string
	unique               int
}{
	{"d84f49c0ea97f9c5d6ab6fcd796c1ae4253616a9", "dedb9dc462f2ff294e8f135cc8b6b4846d8a60e5", "a34311045593bc3dd5808d10e3c37bdc32c0912c14e9ed25428c5ff1f9e84448", 32116},
	{"c11484fd6a566601cff0020ef795cf5553e2e730", "5285a63c105b0725e20a9a06cfde4b0456100870", "3ca5301e69ba5fea3638036664cbdb956cd9338bc3f3cf92d65e4badc9dc8f7a", 32117},
	{"67758255e398db5dc0e32804fc4b4828280091d7", "dedb9dc462f2ff294e8f135cc8b6b4846d8a60e5", "a34311045593bc3dd5808d10e3c37bdc32c0912c14e9ed25428c5ff1f9e84448", 32116},
}

type fullShard struct {
	ID, Bucket, Count      int
	Path                   string `json:"-"`
	Commit, Policy, Digest string
	Bytes, ContentBytes    int64
}

type fullPlan struct {
	Commit, Tree, Policy, Digest, Manifest, Changed string
	Count, Epoch, Unique                            int
	ContentBytes, UniqueBytes, TransferBytes        int64
	Shards                                          []fullShard // Newly staged pages only, even on A-return.
	Cold                                            []fullShard // Original immutable geometry for the two one-file deltas.
}

func (p fullPlan) checksum() string {
	p.Manifest = ""
	b, err := json.Marshal(p)
	if err != nil {
		panic(err) // Only primitive fields and slices.
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (p *fullPlan) valid() bool {
	if p.Epoch < 0 || p.Epoch >= len(fullHistory) || len(p.Cold) != fullColdPages {
		return false
	}
	if p.Epoch == 0 {
		if p.Changed != "" || !slices.Equal(p.Shards, p.Cold) {
			return false
		}
	} else if p.Changed != fullChangedPath || len(p.Shards) != 1 || p.Shards[0].ID != fullColdPages+p.Epoch-1 {
		return false
	}
	want := fullHistory[p.Epoch]
	return p.Policy == fullSourcePolicy && p.Commit == want.commit && p.Tree == want.tree &&
		p.Digest == want.digest && p.Count == fullFileCount && p.Unique == want.unique &&
		p.ContentBytes == fullContentSize && p.Manifest == p.checksum()
}

// An immutable commit is selected explicitly so a complete source can be
// replayed without resetting its HEAD. Prove both ancestry and the exact diff
// before carrying any cold pages forward.
func fullInventory(ctx context.Context, bare, outDir, commit string, prev *fullPlan) (*fullPlan, error) {
	p := &fullPlan{Policy: fullSourcePolicy, Commit: commit}
	if prev != nil {
		if !prev.valid() {
			return nil, errors.New("invalid previous V4 manifest")
		}
		p.Epoch, p.Changed = prev.Epoch+1, fullChangedPath
		p.Cold = slices.Clone(prev.Cold)
	}
	if p.Epoch >= len(fullHistory) || commit != fullHistory[p.Epoch].commit {
		return nil, errors.New("unexpected V4 commit or revision order")
	}
	if err := gitobj.RejectAlternates(bare); err != nil {
		return nil, err
	}
	p.Tree = fullHistory[p.Epoch].tree
	line := commit + " " + p.Tree
	if prev != nil {
		line += " " + prev.Commit
	}
	got, err := gitobj.Output(ctx, bare, 1024, "log", "-1", "--format=%H %T% P", commit, "--")
	if err != nil {
		return nil, err
	}
	if string(got) != line+"\n" {
		return nil, fmt.Errorf("invalid V4 commit/tree/parent: %q", got)
	}
	if prev != nil {
		diff, err := gitobj.Output(ctx, bare, 8192, "diff-tree", "-r", "--no-commit-id", "--name-status", "-z", prev.Commit, commit, "--")
		if err != nil {
			return nil, err
		}
		if string(diff) != "M\x00"+fullChangedPath+"\x00" {
			return nil, fmt.Errorf("unexpected V4 delta: %q", diff)
		}
	}
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(outDir, "pages-")
	if err != nil {
		return nil, err
	}
	if err := p.scan(ctx, bare, dir); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if prev == nil {
		p.Cold = slices.Clone(p.Shards)
	}
	p.Manifest = p.checksum()
	if !p.valid() {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("V4 census mismatch: %d paths, %d bytes, %d blobs, digest %s", p.Count, p.ContentBytes, p.Unique, p.Digest)
	}
	return p, nil
}

func (p *fullPlan) scan(ctx context.Context, bare, dir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitobj.Command(ctx, bare, "ls-tree", "--full-tree", "-rzl", p.Commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	blobs, err := gitobj.NewBatchBlobReader(ctx, bare)
	if err == nil {
		err = p.census(ctx, bufio.NewReaderSize(stdout, 8192), blobs, dir)
	}
	if err != nil {
		cancel()
	}
	return errors.Join(err, cmd.Wait(), blobs.Close())
}

// Only the unique object dictionary and a single bounded page are retained.
// A skipped document still costs the bytes of its name in the pinned Zoekt
// builder. Flush *after* the document which exceeds the limit, never before.
type fullObject struct {
	content []byte
	indexed int
}

func fullCheckObject(check *index.DocChecker, oid string, b []byte) (fullObject, error) {
	h := sha1.New() // V4 uses Git's SHA-1 object format.
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	if hex.EncodeToString(h.Sum(nil)) != oid {
		return fullObject{}, errors.New("V4 blob identity mismatch")
	}
	obj := fullObject{content: b}
	if check.Check(b, 20_000, false) == index.SkipReasonNone {
		obj.indexed = len(b)
	}
	return obj, nil
}

func (p *fullPlan) census(ctx context.Context, r *bufio.Reader, blobs *gitobj.BatchBlobReader, dir string) error {
	h := sha256.New()
	var framed int64
	// Match t421.treeInventoryAccumulator's length-prefixed field stream.
	frame := func(value string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(value)))
		h.Write(n[:])
		io.WriteString(h, value)
		framed += 8 + int64(len(value))
	}
	frame("t421-expected-combined-tree-inventory-v1")
	cache := make(map[string]fullObject)
	var check index.DocChecker
	var last string
	var page fullPage
	changed := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := r.ReadSlice(0)
		if err == io.EOF && len(raw) == 0 {
			break
		}
		if err != nil {
			return fmt.Errorf("V4 tree line: %w", err)
		}
		header, name, ok := strings.Cut(string(raw[:len(raw)-1]), "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 || fields[0] != "100644" || fields[1] != "blob" ||
			len(fields[2]) != 40 || !gitobj.IsObjectID(fields[2]) || repopath.Validate(name) != nil ||
			name <= last || name == ".sourcegraph/ignore" || p.Count >= fullFileCount {
			return fmt.Errorf("invalid V4 entry %d", p.Count)
		}
		oid := fields[2]
		size, err := strconv.Atoi(fields[3])
		if err != nil || size < 0 || size > fullMaxFile {
			return fmt.Errorf("invalid V4 blob size for %s", name)
		}
		obj, ok := cache[oid]
		if !ok {
			if len(cache) >= fullMaxUnique || p.UniqueBytes+int64(size) > fullMaxPage {
				return errors.New("V4 dictionary limit exceeded")
			}
			b, err := blobs.ReadBlob(ctx, oid, int64(size))
			if err != nil {
				return err
			}
			obj, err = fullCheckObject(&check, oid, b)
			if err != nil {
				return err
			}
			cache[oid] = obj
			p.UniqueBytes += int64(size)
		}
		if len(obj.content) != size {
			return fmt.Errorf("V4 object size mismatch for %s", name)
		}
		last = name
		frame(name)
		frame(fields[0])
		frame(fields[3])
		frame(oid)
		p.Count++
		p.ContentBytes += int64(size)
		if name == fullChangedPath {
			if len(p.Shards) != 0 || size != 4608 {
				return errors.New("V4 changed path moved outside first shard or changed size")
			}
			changed = true
		} else if p.Epoch != 0 {
			continue
		}
		if page.Count == 0 {
			page.start(p)
		}
		if err := page.add(name, oid, obj); err != nil {
			return err
		}
		if page.geometry > fullShardLimit {
			if err := page.flush(dir, p); err != nil {
				return err
			}
		}
	}
	p.Unique = len(cache)
	p.Digest = hex.EncodeToString(h.Sum(nil))
	if !changed || framed != 241_613_739 {
		return fmt.Errorf("incomplete V4 inventory: %d framed bytes", framed)
	}
	return page.flush(dir, p)
}

// A page carries its own OID dictionary. A name and OID are followed by
// length-prefixed content only on the first use of that OID in this page.
type fullPage struct {
	fullShard
	buf      bytes.Buffer
	seen     map[string]bool
	geometry int
}

func (s fullShard) header() string {
	return fmt.Sprintf("%s %s %d %d\n", s.Policy, s.Commit, s.ID, s.Bucket)
}

func (page *fullPage) start(p *fullPlan) {
	id, bucket := len(p.Shards), len(p.Shards)%4
	if p.Epoch != 0 {
		id, bucket = len(p.Cold)+p.Epoch-1, 0
	}
	page.fullShard = fullShard{ID: id, Bucket: bucket, Commit: p.Commit, Policy: p.Policy}
	page.seen = make(map[string]bool)
	page.buf.Reset()
	page.buf.WriteString(page.header())
	page.geometry = 0
}

func (page *fullPage) add(name, oid string, obj fullObject) error {
	n := 2 + len(name) + len(oid)
	if !page.seen[oid] {
		n += 4 + len(obj.content)
	}
	if page.Count >= fullMaxDocs || page.buf.Len()+n > fullMaxPage {
		return errors.New("V4 page too large")
	}
	var raw [4]byte
	binary.BigEndian.PutUint16(raw[:2], uint16(len(name)))
	page.buf.Write(raw[:2])
	page.buf.WriteString(name)
	page.buf.WriteString(oid)
	if !page.seen[oid] {
		binary.BigEndian.PutUint32(raw[:], uint32(len(obj.content)))
		page.buf.Write(raw[:])
		page.buf.Write(obj.content)
		page.seen[oid] = true
	}
	page.Count++
	page.ContentBytes += int64(len(obj.content))
	page.geometry += len(name) + obj.indexed
	return nil
}

func (page *fullPage) flush(dir string, p *fullPlan) error {
	if page.Count == 0 {
		return nil
	}
	if page.ID >= fullMaxShards {
		return errors.New("too many V4 shards")
	}
	page.Path = filepath.Join(dir, fmt.Sprintf("%05d.bin", page.ID))
	page.Bytes = int64(page.buf.Len())
	page.Digest = fmt.Sprintf("%x", sha256.Sum256(page.buf.Bytes()))
	if err := os.WriteFile(page.Path, page.buf.Bytes(), 0600); err != nil {
		return err
	}
	p.Shards = append(p.Shards, page.fullShard)
	p.TransferBytes += page.Bytes
	page.Count = 0
	return nil
}

func readFullShard(ctx context.Context, r io.Reader, meta fullShard, emit func(index.Document) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if meta.Policy != fullSourcePolicy || meta.ID < 0 || meta.ID >= fullMaxShards ||
		meta.Bytes <= 0 || meta.Bytes > fullMaxPage || meta.Count <= 0 || meta.Count > fullMaxDocs {
		return errors.New("invalid V4 page metadata")
	}
	delta := meta.ID >= fullColdPages
	if delta {
		if meta.Commit != fullHistory[meta.ID-fullColdPages+1].commit || meta.Bucket != 0 || meta.Count != 1 || meta.ContentBytes != 4608 {
			return errors.New("invalid V4 delta page")
		}
	} else if meta.Commit != fullHistory[0].commit || meta.Bucket != meta.ID%4 {
		return errors.New("invalid V4 cold page owner")
	}
	data := make([]byte, meta.Bytes+1)
	n, err := io.ReadFull(r, data)
	if err != nil && err != io.ErrUnexpectedEOF {
		return err
	}
	data = data[:n]
	if int64(n) != meta.Bytes || fmt.Sprintf("%x", sha256.Sum256(data)) != meta.Digest ||
		!bytes.HasPrefix(data, []byte(meta.header())) {
		return errors.New("V4 page identity mismatch")
	}
	buf := bytes.NewBuffer(data[len(meta.header()):])
	cache := make(map[string]fullObject)
	var check index.DocChecker
	var last string
	var total int64
	var geometry int
	for range meta.Count {
		if err := ctx.Err(); err != nil {
			return err
		}
		if buf.Len() < 2 || geometry > fullShardLimit {
			return errors.New("invalid V4 page boundary")
		}
		n := int(binary.BigEndian.Uint16(buf.Next(2)))
		if n > repopath.MaxBytes || buf.Len() < n+40 {
			return errors.New("invalid V4 path frame")
		}
		name, oid := string(buf.Next(n)), string(buf.Next(40))
		if name <= last || repopath.Validate(name) != nil || (delta && name != fullChangedPath) {
			return errors.New("invalid or unordered V4 path")
		}
		last = name
		obj, ok := cache[oid]
		if !ok {
			if buf.Len() < 4 || len(cache) >= fullMaxUnique {
				return errors.New("invalid V4 page dictionary")
			}
			size := int(binary.BigEndian.Uint32(buf.Next(4)))
			if size < 0 || size > fullMaxFile || buf.Len() < size {
				return errors.New("invalid V4 blob frame")
			}
			obj, err = fullCheckObject(&check, oid, slices.Clip(buf.Next(size)))
			if err != nil {
				return err
			}
			cache[oid] = obj
		}
		total += int64(len(obj.content))
		if total > meta.ContentBytes || total > fullShardLimit+fullMaxFile+fullMaxPage {
			return errors.New("V4 page expansion exceeds limit")
		}
		geometry += len(name) + obj.indexed
		if err := emit(index.Document{Name: name, Content: obj.content, Branches: []string{"HEAD"}}); err != nil {
			return err
		}
	}
	if buf.Len() != 0 || total != meta.ContentBytes {
		return errors.New("V4 page accounting mismatch")
	}
	return nil
}

func TestFullSourceInventory(t *testing.T) {
	bare := os.Getenv("PHEBS_P6_SOURCE_BARE")
	if bare == "" {
		t.Skip("set PHEBS_P6_SOURCE_BARE to a completed T42.1 V4 repository")
	}
	dir := t.TempDir()
	var prev *fullPlan
	for epoch, rev := range fullHistory {
		p, err := fullInventory(t.Context(), bare, dir, rev.commit, prev)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		var last string
		for _, s := range p.Shards {
			f, err := os.Open(s.Path)
			if err != nil {
				t.Fatal(err)
			}
			err = readFullShard(t.Context(), f, s, func(doc index.Document) error {
				if doc.Name <= last || !slices.Equal(doc.Branches, []string{"HEAD"}) {
					return errors.New("unordered V4 source or branch mismatch")
				}
				last = doc.Name
				count++
				return nil
			})
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
		}
		if epoch == 0 && count != fullFileCount || epoch > 0 && (count != 1 || last != fullChangedPath) {
			t.Fatalf("epoch %d replayed %d documents", epoch, count)
		}
		t.Logf("epoch %d: %d paths, %d unique blobs (%d bytes), %d pages (%d bytes), first page %+v", epoch, p.Count, p.Unique, p.UniqueBytes, len(p.Shards), p.TransferBytes, p.Shards[0])
		prev = p
	}
}

func TestFullSourcePageIntegrity(t *testing.T) {
	// Two paths refer to one blob. The receiver must reread the dictionary
	// entry for the second document without accepting an unverified object.
	var page fullPage
	p := &fullPlan{Commit: fullHistory[0].commit, Policy: fullSourcePolicy}
	page.start(p)
	object := fullObject{content: []byte("hello\n"), indexed: 6}
	for _, path := range []string{"one.txt", "two.txt"} {
		if err := page.add(path, "ce013625030ba8dba906f756967f9e9ca394464a", object); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.flush(t.TempDir(), p); err != nil {
		t.Fatal(err)
	}
	meta := p.Shards[0]
	data := page.buf.Bytes()
	var names []string
	emit := func(doc index.Document) error {
		if string(doc.Content) != "hello\n" {
			t.Fatal("wrong content")
		}
		names = append(names, doc.Name)
		return nil
	}
	if err := readFullShard(t.Context(), bytes.NewReader(data), meta, emit); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"one.txt", "two.txt"}) {
		t.Fatal(names)
	}
	reject := func(m fullShard, b []byte) {
		t.Helper()
		if err := readFullShard(t.Context(), bytes.NewReader(b), m, emit); err == nil {
			t.Fatalf("accepted invalid V4 page %+v", m)
		}
	}
	reject(meta, data[:len(data)-1])
	reject(meta, append(bytes.Clone(data), 0))
	wrong := meta
	wrong.Bucket++
	reject(wrong, data)
	wrong = meta
	wrong.Count++
	reject(wrong, data)
	damaged := bytes.Clone(data)
	damaged[bytes.Index(damaged, object.content)] ^= 1
	reject(meta, damaged)
	meta.Digest = fmt.Sprintf("%x", sha256.Sum256(damaged))
	reject(meta, damaged)
}
