//go:build !postgresintegration

package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func integrationTracer() pgx.QueryTracer { return nil }
func observePing(bool) struct{}          { return struct{}{} }
func finishPing(struct{})                {}
func queueNow(context.Context) time.Time { return time.Now() }
