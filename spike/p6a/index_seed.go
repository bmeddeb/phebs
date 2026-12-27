package p6a

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
)

// seed copies just the selected flat publication. The normal restore path
// revalidates those bytes and derives a fresh lifecycle root. No prior tree,
// in-progress build, service catalog, or inode is shared between attempts.
func (a *indexAttempt) seed(ctx context.Context, dst string) (map[string]os.FileInfo, int64, error) {
	p := a.publication
	src, repo := filepath.Join(a.dir, "index"), p.Grant.Repo
	root, err := focusedindex.ReadSearchGenerationRootContext(ctx, src, repo)
	if err != nil || root.Current.GenerationDigest != p.Digest || !slices.Equal(root.Current.Revisions, p.Revisions) {
		return nil, 0, errIndexGrant
	}
	manifest, source, err := focusedindex.ReadRepositorySearchGenerationContext(ctx, src, repo, p.Revisions)
	if err != nil || manifest.Digest != p.Digest {
		return nil, 0, errIndexGrant
	}
	whole, err := focusedindex.ReadWholeManifestContext(ctx, src, repo, p.Revisions)
	if err != nil {
		return nil, 0, err
	}
	files := []string{repositoryindex.SourceManifestName(repo), focusedindex.WholeManifestName(repo), repositoryindex.SearchManifestName(repo)}
	for _, member := range source.Members {
		files = append(files, member.Name)
	}
	for _, member := range whole.Members {
		files = append(files, member.Name)
		if member.MetaDigest != "" {
			files = append(files, member.MetaName())
		}
	}
	if len(files) != root.Current.FileCount {
		return nil, 0, errIndexGrant
	}
	if err := os.Mkdir(dst, 0700); err != nil {
		return nil, 0, err
	}
	remaining := root.Current.LogicalBytes
	for _, name := range files {
		if err := copySeedFile(ctx, src, dst, name, &remaining); err != nil {
			return nil, 0, err
		}
	}
	if remaining != 0 {
		return nil, 0, errIndexGrant
	}
	if _, err := focusedindex.RecoverSearchPublication(ctx, dst, repo, p.Revisions); err != nil {
		return nil, 0, err
	}
	restored, err := focusedindex.ReadSearchGenerationRootContext(ctx, dst, repo)
	if err != nil || restored.Current.GenerationDigest != p.Digest {
		return nil, 0, errIndexGrant
	}
	seeds := make(map[string]os.FileInfo)
	var copied int64
	for _, member := range manifest.PhysicalRoot.Members {
		info, err := os.Lstat(filepath.Join(dst, member.Name))
		if err != nil {
			return nil, 0, err
		}
		seeds[member.ContentDigest] = info
		copied += member.ContentBytes
	}
	return seeds, copied, nil
}

func copySeedFile(ctx context.Context, src, dst, name string, remaining *int64) error {
	if filepath.Base(name) != name || !filepath.IsLocal(name) {
		return errIndexGrant
	}
	in, err := os.OpenFile(filepath.Join(src, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > *remaining {
		return errIndexGrant
	}
	out, err := os.OpenFile(filepath.Join(dst, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	*remaining -= info.Size()
	_, err = io.CopyN(out, seedReader{ctx, in}, info.Size())
	return errors.Join(err, out.Close())
}

type seedReader struct {
	ctx context.Context
	in  *os.File
}

func (r seedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}
