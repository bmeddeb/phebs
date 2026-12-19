//go:build !postgresintegration

package postgres

import (
	"context"
	"time"
)

func queueNow(context.Context) time.Time { return time.Now() }
