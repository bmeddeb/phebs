//go:build postgresintegration

package postgres

import (
	"context"
	"time"
)

type clockOffset struct{}

// Offset only this operation's application clock. Context deadlines and the
// PostgreSQL server keep real time. Normal builds use time.Now directly.
func queueNow(ctx context.Context) time.Time {
	offset, _ := ctx.Value(clockOffset{}).(time.Duration)
	return time.Now().Add(offset)
}
