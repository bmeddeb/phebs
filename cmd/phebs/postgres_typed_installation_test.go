//go:build postgresintegration

package main

import "github.com/bmeddeb/phebs/internal/store/postgres"

var _ typedInstallationStore = (*postgres.Store)(nil)
