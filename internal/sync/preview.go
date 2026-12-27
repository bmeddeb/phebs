package sync

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

// One preview may list several scopes. Charge all of them, including excluded
// and duplicate rows, against one budget. Never return a truncated listing.
type previewBudget struct {
	requests int
	bytes    int64
	rows     int
}

var errPreview = errors.New("connection discovery preview unavailable")

// PreviewConnection takes a resolved, operator-approved connection. Generic
// Git has one identity and requires no I/O. Hosted previews share the sync
// adapters' listing and clone-origin checks, without a store or ACL sink.
// Host errors can include untrusted URLs or credential material.
func PreviewConnection(ctx context.Context, conn config.Connection) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if conn.Type == "git" {
		source, err := resolveGenericGitSource(conn.URL)
		if err != nil || source.cloneURL != conn.URL {
			return nil, errPreview
		}
		return []string{source.repoName}, nil
	}

	d := hostedDiscovery{}
	d.client.preview = &previewBudget{requests: 256, bytes: 32 << 20, rows: 25000}
	names, err := d.list(ctx, conn)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errPreview
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// The client is local to one sequential listing. Bound the bytes decoded
// even for compressed responses and a host ignoring its requested page size.
func (c *hostClient) decode(body io.Reader, out any) error {
	if c.preview == nil {
		return json.NewDecoder(body).Decode(out)
	}
	n := min(c.preview.bytes, 2<<20)
	r := &io.LimitedReader{R: body, N: n}
	data, err := io.ReadAll(r)
	c.preview.bytes -= n - r.N
	if r.N == 0 || err != nil {
		return errPreview
	}
	return json.Unmarshal(data, out)
}

func (c *hostClient) countRows(n int) error {
	if c.preview != nil {
		c.preview.rows -= n
		if c.preview.rows < 0 {
			return errPreview
		}
	}
	return nil
}

func (c *hostClient) checkPreviewName(name, cloneURL string) error {
	// The token may be an installation token minted during discovery.
	_, token, _ := strings.Cut(c.auth, " ")
	// An origin match alone does not rule out a different or unsafe path.
	cloneName, err := RepoName(cloneURL)
	if err != nil || cloneName != name || (token != "" && strings.Contains(name, token)) {
		return errPreview
	}
	return nil
}
