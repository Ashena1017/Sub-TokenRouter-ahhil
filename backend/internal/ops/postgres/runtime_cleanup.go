package postgres

import (
	"context"
	"time"
)

// runtime_cleanup.go expires only runtime numeric arrays within the existing
// system-metric table. Whole-row cleanup keeps its original retention policy, so
// this independent upper bound cannot lengthen storage of other operational data
// or preserve runtime fields after their containing row has been removed.
// Each update selects a bounded set of expired rows and clears just its numeric
// array, allowing ordinary metric queries and cleanup to keep using those rows.
//
// Batches commit independently. Cancellation or a database error stops later work
// while completed batches remain cleared; another cleanup pass can continue from
// the remaining non-null arrays. The existing cleanup lease controls invocation,
// and each SQL operation has its own timeout. Pacing between full batches listens
// to the caller's context so shutdown does not wait through an unconditional sleep.

// ClearRuntimeMetrics clears expired arrays in bounded independently committed batches.
// Cancellation stops subsequent work while preserving completed updates. The caller
// holds the existing cleanup lease and supplies validated batch pacing values.
func (store *CleanupStore) ClearRuntimeMetrics(ctx context.Context, cutoff time.Time, batch int, pause time.Duration) error {
	for {
		queryCtx, cancel := context.WithTimeout(ctx, opsCleanupBatchTimeout)
		result, err := store.db.ExecContext(queryCtx, `WITH expired AS (SELECT id FROM ops_system_metrics WHERE created_at < $1 AND runtime_metrics IS NOT NULL ORDER BY created_at,id LIMIT $2) UPDATE ops_system_metrics SET runtime_metrics=NULL WHERE id IN (SELECT id FROM expired)`, cutoff, batch)
		cancel()
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count < int64(batch) {
			return nil
		}
		// Yield between full batches using the cleanup context so shutdown or
		// administrative cancellation does not wait for a noninterruptible pacing sleep.
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
