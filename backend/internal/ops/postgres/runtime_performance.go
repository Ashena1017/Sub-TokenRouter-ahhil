package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// runtime_performance.go stores runtime observations in a fixed numeric array
// and reads bounded chart buckets from system metrics. Array positions match
// ops.RuntimeMetricCount and the panel's metric names. Null elements represent
// unavailable measurements, including the first counter sample after startup.
//
// A generated time series supplies empty buckets when persistence failed or
// monitoring was disabled. Ordinary values use a mean across saved minutes;
// pause percentiles use a maximum and are identified as such by the client.
// Query bounds and cancellation limit storage work, while the result always
// contains at most 1,440 points. Legacy rows with no runtime array contribute
// gaps rather than zero memory, CPU, or pause observations.

// runtimeArrayScan decodes the fixed numeric SQL array into one bounded allocation.
// Values are owned by this scanner after Scan returns; result pointers can retain
// its storage independently of the database driver's temporary text buffer.
type runtimeArrayScan struct {
	values [ops.RuntimeMetricCount]float64 // independent decoded numeric scalar storage
	valid  [ops.RuntimeMetricCount]bool    // presence of each measured scalar
}

// runtimeArray encodes the fixed observation array with nullable elements.
// An absent snapshot becomes SQL NULL, allowing existing metric writers and
// historical rows to remain distinguishable from measured runtime observations.
func runtimeArray(point *ops.RuntimePoint) any {
	if point == nil {
		return nil
	}
	values := make([]sql.NullFloat64, ops.RuntimeMetricCount)
	for index, value := range point.Values {
		if value != nil {
			values[index] = sql.NullFloat64{Float64: *value, Valid: true}
		}
	}
	return pq.Array(values)
}

// Scan accepts PostgreSQL's unquoted numeric array text or a SQL null array.
// RuntimeHistory constructs exactly fourteen nullable numbers in SQL. Rejecting another
// shape protects the shared metric order, while direct numeric decoding avoids the
// reflection and intermediate slices used by a generic array scanner for every row.
// Null elements retain absence independently from measured zero; source bytes are
// consumed before return and are never stored in the returned chart points.
func (array *runtimeArrayScan) Scan(source any) error {
	*array = runtimeArrayScan{}
	if source == nil {
		return nil
	}
	var raw string
	switch value := source.(type) {
	case []byte:
		raw = string(value)
	case string:
		raw = value
	default:
		return fmt.Errorf("unexpected runtime array type %T", source)
	}
	if len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
		return fmt.Errorf("invalid runtime array")
	}
	raw = raw[1 : len(raw)-1]
	for index := range array.values {
		value, rest, more := strings.Cut(raw, ",")
		if more != (index < ops.RuntimeMetricCount-1) {
			return fmt.Errorf("invalid runtime metric count")
		}
		if value != "NULL" {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return err
			}
			array.values[index], array.valid[index] = parsed, true
		}
		raw = rest
	}
	return nil
}

// RuntimeHistory reads global one-minute samples into a bounded chart series.
// It rejects unsupported windows before querying and keeps missing buckets as
// null arrays. The caller receives independent values after rows are closed.
//
// Each output bucket combines persisted minute values, with maximum pause percentiles
// and ordinary means for other observations. Generating the bucket timeline separately
// keeps missing measurements visible when writes fail or sampling is disabled. Both
// time range and point count are validated before SQL execution; a bounded context
// also limits database work. The fixed array decoder copies every non-null number so
// no returned pointer refers to driver-owned row buffers.
func (store *Store) RuntimeHistory(ctx context.Context, start, end time.Time, seconds int) ([]ops.RuntimePoint, error) {
	if !end.After(start) || end.Sub(start) > 30*24*time.Hour || seconds < 60 || end.Sub(start).Seconds()/float64(seconds) > 1439 {
		return nil, fmt.Errorf("invalid runtime history window")
	}
	expressions := make([]string, ops.RuntimeMetricCount)
	for index := range expressions {
		aggregate := "AVG"
		if index == 9 || index == 10 {
			aggregate = "MAX"
		}
		expressions[index] = fmt.Sprintf("%s(runtime_metrics[%d])", aggregate, index+1)
	}
	query := `WITH samples AS (
 SELECT date_bin($3 * interval '1 second', created_at, timestamptz '1970-01-01') AS bucket,
 ARRAY[` + strings.Join(expressions, ",") + `] AS values
 FROM ops_system_metrics
 WHERE created_at >= $1 AND created_at < $2 AND window_minutes = 1
 AND platform IS NULL AND group_id IS NULL AND runtime_metrics IS NOT NULL
 GROUP BY bucket
), buckets AS (
 SELECT generate_series(
 date_bin($3 * interval '1 second', $1::timestamptz, timestamptz '1970-01-01'),
 date_bin($3 * interval '1 second', $2::timestamptz - interval '1 microsecond', timestamptz '1970-01-01'),
 $3 * interval '1 second') AS bucket
)
SELECT buckets.bucket, samples.values FROM buckets
LEFT JOIN samples USING (bucket) ORDER BY buckets.bucket LIMIT 1440`
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := store.db.QueryContext(queryCtx, query, start, end, seconds)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	points := make([]ops.RuntimePoint, 0, 1440)
	for rows.Next() {
		var point ops.RuntimePoint
		var values runtimeArrayScan
		if err := rows.Scan(&point.At, &values); err != nil {
			return nil, err
		}
		for index := range values.values {
			if values.valid[index] {
				point.Values[index] = &values.values[index]
			}
		}
		points = append(points, point)
	}
	return points, rows.Err()
}
