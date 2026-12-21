//go:build !postgresintegration

package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func commandOnly(ctx context.Context) context.Context { return ctx }

func integrationTracer() pgx.QueryTracer { return nil }
func observePing(bool) struct{}          { return struct{}{} }
func finishPing(struct{})                {}
