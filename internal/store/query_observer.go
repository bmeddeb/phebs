//go:build !postgresintegration

package store

func observeStoreQuery() {}

func observeStoreRows[T any](_ T) {}
