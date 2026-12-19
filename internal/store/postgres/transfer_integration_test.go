//go:build postgresintegration

package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Exercise the production unnest join, including the collation of every
// key. An index scan with only a filter would still rescan the whole table.
func TestPostgresTransferPagePlans(t *testing.T) {
	ctx := t.Context()
	_, admin := retentionAdmin(t, "phebs_readback")
	tx, err := admin.Begin(ctx)
	retentionOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	check := func(table *transferTable) {
		t.Helper()
		batch := make([][]any, archiveRows)
		for i := range batch {
			batch[i] = make([]any, len(table.columns))
			for j := 0; j < table.keys; j++ {
				index := table.keyIndex(j)
				switch table.columns[index] {
				case "owner_key":
					batch[i][index] = ownerKey(fmt.Sprint(i + 1))
				case "revision":
					batch[i][index] = int64(i + 1)
				default:
					batch[i][index] = fmt.Sprint(i + 1)
				}
			}
		}
		query, args, err := table.pageQuery(batch)
		retentionOK(t, err)
		rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) "+query, args...)
		retentionOK(t, err)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		retentionOK(t, err)
		plan := strings.Join(lines, "\n")
		for _, line := range lines {
			if strings.Contains(line, "Index Cond:") {
				for i := 0; i < table.keys; i++ {
					key := table.columns[table.keyIndex(i)]
					if !strings.Contains(line, "k."+key) {
						t.Fatalf("%s missing index key %s:\n%s", table.name, key, plan)
					}
				}
				t.Log(table.name, strings.TrimSpace(line))
				return
			}
		}
		t.Fatalf("%s page has no indexed lookup:\n%s", table.name, plan)
	}
	tables := transferTables()
	// At scale require an indexed lookup with the normal planner.
	_, err = tx.Exec(ctx, `INSERT INTO phebs.evidence_atom SELECT n::text, 'x' FROM generate_series(1,200000) n;
	 ANALYZE phebs.evidence_atom`)
	retentionOK(t, err)
	check(tables["evidence_atom"])
	// For tiny or empty fixtures test index eligibility, not the cost
	// preference for scanning one heap page. auth_setup is a singleton.
	_, err = tx.Exec(ctx, "SET LOCAL enable_seqscan=off; SET LOCAL enable_hashjoin=off; SET LOCAL enable_mergejoin=off")
	retentionOK(t, err)
	for name, table := range tables {
		if name != "auth_setup" {
			check(table)
		}
	}
}

func TestPostgresTransferCancelAfterInstall(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_transfer_cancel")
	retentionOK(t, Migrate(ctx, cfg))
	c, err := poolConfig(cfg, migrator)
	retentionOK(t, err)
	conn, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	retentionOK(t, err)
	defer closeSession(conn)
	retentionOK(t, c.AfterConnect(ctx, conn))
	id, err := inspectLockedTransferTarget(ctx, conn)
	retentionOK(t, err)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cut := TransferCutover{Binding: "fixture", Target: t.TempDir(), Install: func() error {
		cancel()
		return nil
	}}
	retentionOK(t, quarantineTarget(ctx, conn, id.Installation, cut.Binding, cut.Target))
	tx, err := conn.Begin(ctx)
	retentionOK(t, err)
	retentionOK(t, commitTransfer(child, tx, id.Installation, cut))
	var committed bool
	retentionOK(t, conn.QueryRow(ctx, "SELECT epoch=1 AND to_regclass('phebs.restore_pending') IS NULL FROM phebs.installation").Scan(&committed))
	if child.Err() == nil || !committed {
		t.Fatal("cancellation after file installation interrupted transfer finalization")
	}
}
