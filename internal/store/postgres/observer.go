//go:build !postgresintegration

package postgres

import "github.com/jackc/pgx/v5"

func integrationTracer() pgx.QueryTracer { return nil }
func observePing(bool) struct{}          { return struct{}{} }
func finishPing(struct{})                {}
