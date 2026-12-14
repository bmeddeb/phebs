//go:build postgresintegration

package store

import "sync/atomic"

var sdkQueries atomic.Uint64

func observeStoreQuery() { sdkQueries.Add(1) }

// IntegrationQueries counts SDK query batches in the serial integration test.
func IntegrationQueries() uint64 { return sdkQueries.Load() }
