//go:build postgresintegration

package store

import (
	"reflect"
	"sync/atomic"

	surrealdb "github.com/surrealdb/surrealdb.go"
)

var sdkQueries atomic.Uint64

func observeStoreQuery() { sdkQueries.Add(1) }

// IntegrationQueries counts SDK query batches in the serial integration test.
func IntegrationQueries() uint64 { return sdkQueries.Load() }

var sdkRows atomic.Uint64

func observeStoreRows[T any](results *[]surrealdb.QueryResult[T]) {
	if results == nil {
		return
	}
	for _, r := range *results {
		value := reflect.ValueOf(r.Result)
		if value.Kind() == reflect.Slice {
			sdkRows.Add(uint64(value.Len()))
		}
	}
}

// IntegrationRows counts result rows, including returned control projections.
func IntegrationRows() uint64 { return sdkRows.Load() }
