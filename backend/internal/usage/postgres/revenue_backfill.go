package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// revenue_backfill.go repairs the fixed revenue window recorded by schema
// preparation. Purchases use their existing unique event identity, and usage
// normalization derives its result from stored allocations. Each bounded batch
// commits its source corrections, staged sums, and cursor in one transaction.
//
// Staging keeps incomplete hours out of published analytics. Completed hours
// update monetary totals only when request counts and immutable cost evidence
// agree with the existing aggregate, so concurrent live rebuilding or retained
// historical summaries cannot be silently replaced by partial source data.
// The current hour belongs to live aggregation. Errors pause this independent
// job and retain its cursor; application serving and financial balances continue.

const (
	// Revenue dimensions and additive metrics mirror the hourly analytics schema.
	// They are internal SQL identifiers, never supplied through an HTTP request.
	revenueDimensions = "bucket_start,user_id,billing_user_id,team_id,api_key_id,group_id,requested_model,request_type,stream,billing_type,billing_mode,platform,inbound_endpoint,request_source"
	revenueMetrics    = "total_requests,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens,total_cost,actual_cost,provider_cost,total_duration_ms,duration_count,incomplete_cost_requests,balance_cost,ttft_sum_ms,ttft_sample_count,tps_sum,tps_sample_count"
)

// RevenueBackfill owns bounded batch operations on the shared application database.
type RevenueBackfill struct{ db *sql.DB } // borrowed application SQL pool

// NewRevenueBackfill binds batch processing to an already initialized database pool.
func NewRevenueBackfill(db *sql.DB) *RevenueBackfill { return &RevenueBackfill{db: db} }

// Status returns durable progress without acquiring the worker's row lock.
// Call after required schema preparation. Errors describe unavailable progress
// and must not be displayed as a completed or empty repair window.
func (r *RevenueBackfill) Status(ctx context.Context) (*usage.RevenueBackfillState, error) {
	state := &usage.RevenueBackfillState{}
	err := r.db.QueryRowContext(ctx, "SELECT start_at,end_at,phase,paused,cursor_at,cursor_id,publish_at,processed,last_error,updated_at FROM usage_revenue_backfill WHERE id=1").Scan(
		&state.StartAt, &state.EndAt, &state.Phase, &state.Paused, &state.CursorAt, &state.CursorID, &state.PublishAt, &state.Processed, &state.LastError, &state.UpdatedAt)
	return state, err
}

// SetPaused changes operator admission for subsequent batches and retains the cursor.
// A currently committing batch finishes first under the same row lock. Resuming
// clears its prior error and continues the original fixed window.
func (r *RevenueBackfill) SetPaused(ctx context.Context, paused bool) error {
	_, err := r.db.ExecContext(ctx, "UPDATE usage_revenue_backfill SET paused=$1,last_error=CASE WHEN $1 THEN last_error ELSE '' END,updated_at=NOW() WHERE id=1", paused)
	return err
}

// Run processes at most one bounded batch every two seconds until cancellation.
// The initial delay lets serving and live workers become available first.
// A failed batch pauses the job, preserving progress for operator resumption.
// Cancellation exits after the active batch observes its context and leaves the
// durable cursor at its last committed value. Error publication has its own
// short budget within the service lifetime; if storage also rejects that write,
// the next timer tick retries from the committed cursor. Callers await Run
// before releasing the database pool it borrows.
func (r *RevenueBackfill) Run(ctx context.Context) {
	initial := time.NewTimer(30 * time.Second)
	defer initial.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initial.C:
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		batch, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := r.step(batch)
		cancel()
		if err != nil && ctx.Err() == nil {
			// Preserve the failed batch cursor even if reporting also fails. A later
			// tick may retry, while a successful report pauses subsequent source work.
			report, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, _ = r.db.ExecContext(report, "UPDATE usage_revenue_backfill SET paused=TRUE,last_error=$1,updated_at=NOW() WHERE id=1", err.Error())
			cancel()
		}
	}
}

// step commits one phase transition or source batch with its durable progress.
// It serializes through the singleton row and applies short SQL lock and
// execution budgets. Paused and completed jobs perform no source work.
//
// Cursor movement and staged sums share the transaction with source fixes,
// preventing retries from adding a batch twice. Publication checks aggregate
// evidence before updating existing monetary fields; a disagreement rolls back
// the hour and pauses the worker through Run. The caller cancels the entire
// transaction when application shutdown or the per-batch deadline arrives.
func (r *RevenueBackfill) step(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='3s'"); err != nil {
		return err
	}
	state := &usage.RevenueBackfillState{}
	err = tx.QueryRowContext(ctx, "SELECT start_at,end_at,phase,paused,cursor_at,cursor_id,publish_at,processed,last_error,updated_at FROM usage_revenue_backfill WHERE id=1 FOR UPDATE SKIP LOCKED").Scan(
		&state.StartAt, &state.EndAt, &state.Phase, &state.Paused, &state.CursorAt, &state.CursorID, &state.PublishAt, &state.Processed, &state.LastError, &state.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state.Paused || state.Phase == "done" {
		return nil
	}
	switch state.Phase {
	case "purchases":
		err = r.purchases(ctx, tx, state)
	case "usage":
		err = r.usage(ctx, tx, state)
	case "publish":
		err = r.publishHour(ctx, tx, state)
	case "daily":
		day := state.PublishAt
		if day.After(state.EndAt.Add(24 * time.Hour)) {
			state.Phase = "done"
			break
		}
		store := NewAggregationStoreWithSQL(tx, timezone.NewCalendar(time.UTC))
		err = store.rebuildUsageAnalyticsDailyRangeInTx(ctx, day, day.Add(24*time.Hour))
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE usage_dashboard_daily d SET actual_cost=t.amount FROM (
    SELECT bucket_start::date AS day,SUM(actual_cost) AS amount FROM usage_dashboard_hourly
    WHERE bucket_start >= $1::date::timestamptz AND bucket_start < $2::date::timestamptz
    GROUP BY 1) t WHERE d.bucket_date=t.day`, day, day.Add(24*time.Hour))
		}
		state.PublishAt = day.Add(24 * time.Hour)
	default:
		return fmt.Errorf("unknown revenue repair phase %q", state.Phase)
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE usage_revenue_backfill SET phase=$1,cursor_at=$2,cursor_id=$3,publish_at=$4,processed=$5,updated_at=NOW(),last_error='' WHERE id=1", state.Phase, state.CursorAt, state.CursorID, state.PublishAt, state.Processed)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// purchases records at most one hundred paid grants using their unique event IDs.
// Source selection remains inside the fixed repair window. Empty selection
// advances to usage normalization at the beginning of the first affected hour.
func (r *RevenueBackfill) purchases(ctx context.Context, tx *sql.Tx, state *usage.RevenueBackfillState) error {
	rows, err := tx.QueryContext(ctx, `SELECT pack.id,usage_record_credit_pack_purchase(pack)
 FROM credit_packs pack WHERE pack.id>$1 AND pack.starts_at >= $2 AND pack.starts_at < $3
 AND pack.assigned_by IS NULL AND pack.price>0 ORDER BY pack.id LIMIT 100`, state.CursorID, state.StartAt, state.EndAt)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		var ignored any
		if err := rows.Scan(&state.CursorID, &ignored); err != nil {
			return err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	state.Processed += int64(count)
	if count == 0 {
		state.Phase = "usage"
		state.CursorID = 0
		state.CursorAt = state.StartAt.UTC().Truncate(time.Hour)
	}
	return nil
}

// usage normalizes at most one thousand rows and accumulates unpublished hourly sums.
// Rows outside the exact window contribute to complete endpoint-hour aggregates
// while retaining their recorded fee. Financial balances and pack quotas remain untouched.
//
// The temporary batch fixes row identity before updates. Both the source and
// temporary representation derive the same idempotent fee from allocations;
// accumulation then uses that representation. Transaction rollback removes the
// temporary table and staged increments together with cursor movement, allowing
// the exact batch to be retried after interruption.
func (r *RevenueBackfill) usage(ctx context.Context, tx *sql.Tx, state *usage.RevenueBackfillState) error {
	endHour := state.EndAt.UTC().Truncate(time.Hour)
	if endHour.Before(state.EndAt) {
		endHour = endHour.Add(time.Hour)
	}
	// Include the complete final hour so a job resumed after a long pause can
	// publish that hour independently of the live aggregator's recent lookback.
	_, err := tx.ExecContext(ctx, `CREATE TEMP TABLE revenue_batch ON COMMIT DROP AS
 SELECT * FROM usage_logs WHERE created_at >= $1 AND created_at < $2
 AND (created_at,id)>($3,$4) ORDER BY created_at,id LIMIT 1000`,
		state.StartAt.UTC().Truncate(time.Hour), endHour, state.CursorAt, state.CursorID)
	if err != nil {
		return err
	}
	var nextAt time.Time
	var nextID int64
	err = tx.QueryRowContext(ctx, "SELECT created_at,id FROM revenue_batch ORDER BY created_at DESC,id DESC LIMIT 1").Scan(&nextAt, &nextID)
	if errors.Is(err, sql.ErrNoRows) {
		state.Phase = "publish"
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE usage_logs ul SET actual_cost=usage_credit_pack_revenue(ul.actual_cost,ul.billing_allocations)
 FROM revenue_batch b WHERE ul.id=b.id AND b.created_at >= $1 AND b.created_at < $2 AND b.request_source='user'
 AND ul.actual_cost IS DISTINCT FROM usage_credit_pack_revenue(ul.actual_cost,ul.billing_allocations)`, state.StartAt, state.EndAt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE revenue_batch SET actual_cost=usage_credit_pack_revenue(actual_cost,billing_allocations)
 WHERE created_at >= $1 AND created_at < $2 AND request_source='user'`, state.StartAt, state.EndAt)
	if err != nil {
		return err
	}
	additions := make([]string, 0)
	for name := range strings.SplitSeq(revenueMetrics, ",") {
		additions = append(additions, name+"=usage_revenue_backfill_hourly."+name+"+EXCLUDED."+name)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_revenue_backfill_hourly (`+revenueDimensions+","+revenueMetrics+`)
 SELECT date_trunc('hour',ul.created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',`+usageAnalyticsRawDimensionsSQL+`
 COUNT(*) FILTER(WHERE ul.request_source<>'credit_pack_purchase'),
 COALESCE(SUM(ul.input_tokens),0),COALESCE(SUM(ul.output_tokens),0),
 COALESCE(SUM(ul.cache_creation_tokens),0),COALESCE(SUM(ul.cache_read_tokens),0),
 COALESCE(SUM(ul.total_cost),0),COALESCE(SUM(ul.actual_cost),0),
 COALESCE(SUM(COALESCE(ul.provider_stats_cost,ul.total_cost)*COALESCE(ul.provider_rate_multiplier,1)),0),
 COALESCE(SUM(ul.duration_ms),0),COUNT(ul.duration_ms),
 COUNT(*) FILTER(WHERE ul.system_usage->>'cost_state' IN ('unknown','partial')),
 COALESCE(SUM(usage_balance_revenue(ul.actual_cost,ul.balance_amount_usd,ul.subscription_amount_usd,ul.billing_allocations,ul.billing_type)),0),
 COALESCE(SUM(metrics.ttft_ms),0),COUNT(metrics.ttft_ms),COALESCE(SUM(metrics.tps),0),COUNT(metrics.tps)
 FROM revenue_batch ul `+usagePerformanceLateralSQL()+`
 GROUP BY 1,2,3,4,5,6,7,8,9,10,11,12,13,14
 ON CONFLICT (`+revenueDimensions+") DO UPDATE SET "+strings.Join(additions, ","))
	if err != nil {
		return err
	}
	var count int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM revenue_batch").Scan(&count); err != nil {
		return err
	}
	state.Processed += count
	state.CursorAt = nextAt
	state.CursorID = nextID
	return nil
}

// publishHour exposes a completed historical hour after checking stored evidence.
// The current hour is left to live rebuilding, whose later watermark includes
// requests accepted after the fixed repair endpoint. A mismatch pauses repair.
//
// Conflict updates retain nonmonetary observations already published by live
// aggregation. Counts and immutable costs must agree before a monetary total
// can replace that row; otherwise the transaction is rolled back. New groups
// copy their full staged metrics. Daily publication follows only after all
// historical hours have passed this evidence check.
func (r *RevenueBackfill) publishHour(ctx context.Context, tx *sql.Tx, state *usage.RevenueBackfillState) error {
	hour := state.PublishAt
	if !hour.Before(state.EndAt) || !hour.Before(time.Now().UTC().Truncate(time.Hour)) {
		state.Phase = "daily"
		state.PublishAt = truncateUsageAnalyticsDay(state.StartAt)
		return nil
	}
	columns := revenueDimensions + "," + revenueMetrics
	// A retained aggregate can outlive all raw rows for one dimension group.
	// Detect that missing evidence before updating totals from the surviving groups.
	var missing bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT "+revenueDimensions+" FROM usage_analytics_hourly WHERE bucket_start=$1 EXCEPT SELECT "+revenueDimensions+" FROM usage_revenue_backfill_hourly WHERE bucket_start=$1)", hour).Scan(&missing); err != nil {
		return err
	}
	if missing {
		return fmt.Errorf("aggregate evidence missing for %s; repair requires retained source records", hour.Format(time.RFC3339))
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO usage_analytics_hourly ("+columns+") SELECT "+columns+`
 FROM usage_revenue_backfill_hourly WHERE bucket_start=$1
 ON CONFLICT (`+revenueDimensions+`) DO UPDATE SET actual_cost=EXCLUDED.actual_cost,balance_cost=EXCLUDED.balance_cost
 WHERE usage_analytics_hourly.total_requests=EXCLUDED.total_requests
 AND usage_analytics_hourly.total_cost=EXCLUDED.total_cost
 AND usage_analytics_hourly.provider_cost=EXCLUDED.provider_cost`, hour)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	var expected int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_revenue_backfill_hourly WHERE bucket_start=$1", hour).Scan(&expected); err != nil {
		return err
	}
	if affected != expected {
		return fmt.Errorf("aggregate evidence changed for %s; resume after live aggregation settles", hour.Format(time.RFC3339))
	}
	_, err = tx.ExecContext(ctx, `UPDATE usage_dashboard_hourly SET actual_cost=(
 SELECT COALESCE(SUM(actual_cost),0) FROM usage_revenue_backfill_hourly WHERE bucket_start=$1)
 WHERE bucket_start=$1`, hour)
	if err != nil {
		return err
	}
	state.PublishAt = hour.Add(time.Hour)
	return nil
}
