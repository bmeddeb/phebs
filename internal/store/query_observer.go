//go:build !postgresintegration

package store

func observeStoreQuery() struct{} { return struct{}{} }
func finishStoreQuery(struct{})   {}

func observeStoreRows[T any](_ T) {}
