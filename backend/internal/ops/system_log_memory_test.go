package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestSystemLogMemoryExpirationSeparatesCategories advances past access retention.
// Error diagnostics must remain queryable while the expired access segment is reclaimed as a batch.
func TestSystemLogMemoryExpirationSeparatesCategories(t *testing.T) {
	m := NewSystemLogMemory(1 << 20)
	now := time.Now()
	m.Append([]*OpsInsertSystemLogInput{
		{CreatedAt: now, Level: "info", Component: "http.access", Message: "access"},
		{CreatedAt: now, Level: "error", Component: "gateway", Message: "error"},
	}, now)
	m.Reclaim(now.Add(time.Hour))
	page, err := m.List(context.Background(), &OpsSystemLogFilter{Page: 1, PageSize: 50})
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Equal(t, "error", page.Logs[0].Message)
	m.Reclaim(now.Add(25 * time.Hour))
	require.Zero(t, m.entries)
	require.Zero(t, m.bytes)
}

// TestSystemLogMemoryCapacityUsesHysteresis writes segments beyond the high watermark.
// Reclamation must stop below the low watermark and manual deletion must leave no retained entry accounting.
func TestSystemLogMemoryCapacityUsesHysteresis(t *testing.T) {
	m := NewSystemLogMemory(10000)
	now := time.Now()
	for range 5 {
		m.Append([]*OpsInsertSystemLogInput{{CreatedAt: now, Level: "info", Component: "http.access", Message: strings.Repeat("x", 1000)}}, now)
	}
	require.LessOrEqual(t, m.bytes, int64(6000))
	deleted, err := m.Delete(context.Background(), &OpsSystemLogCleanupFilter{Component: "http.access"})
	require.NoError(t, err)
	require.Positive(t, deleted)
	require.Zero(t, m.entries)
	require.Zero(t, m.bytes)
	_, err = m.Delete(context.Background(), &OpsSystemLogCleanupFilter{})
	require.Error(t, err)
}

// TestSystemLogMemoryCleanupRejectsIgnoredTime protects retained logs from empty cleanup predicates.
// A supplied zero timestamp is ignored by matching and must not authorize deleting every row.
func TestSystemLogMemoryCleanupRejectsIgnoredTime(t *testing.T) {
	m := NewSystemLogMemory(1 << 20)
	now := time.Now()
	m.Append([]*OpsInsertSystemLogInput{{CreatedAt: now, Level: "error", Message: "keep"}}, now)
	zero := time.Time{}
	deleted, err := m.Delete(context.Background(), &OpsSystemLogCleanupFilter{StartTime: &zero, EndTime: &zero})
	require.Error(t, err)
	require.Zero(t, deleted)
	page, err := m.List(context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
}

// TestSystemLogMemoryQueryMatchesSQLWildcards exercises the existing log search syntax.
// Case folding, escaped percent signs, and single-character wildcards must produce the same filtered rows after switching storage modes.
func TestSystemLogMemoryQueryMatchesSQLWildcards(t *testing.T) {
	m := NewSystemLogMemory(1 << 20)
	now := time.Now()
	m.Append([]*OpsInsertSystemLogInput{
		{CreatedAt: now, Message: "UPSTREAM 90% complete"},
		{CreatedAt: now, Message: "upstream 900 complete"},
		{CreatedAt: now, Message: "request abc"},
	}, now)
	for query, count := range map[string]int{` upstream 90\% `: 1, "UPSTREAM 90_": 2, "request a%c": 1} {
		page, err := m.List(context.Background(), &OpsSystemLogFilter{Query: query})
		require.NoError(t, err)
		require.Equal(t, count, page.Total, query)
	}
}

// TestSystemLogMemoryConcurrentRetention overlaps appends, queries, and administrative deletion.
// Published rows must remain readable while reclamation changes the live segments, and callers may mutate returned metadata independently.
func TestSystemLogMemoryConcurrentRetention(t *testing.T) {
	m := NewSystemLogMemory(1 << 20)
	now := time.Now()
	finished := make(chan struct{})
	// A writer publishes immutable batches while the main goroutine repeatedly
	// snapshots and removes rows; the join covers all writes before final inspection.
	go func() {
		defer close(finished)
		for range 100 {
			m.Append([]*OpsInsertSystemLogInput{{CreatedAt: now, Component: "gateway", Message: "sample", ExtraJSON: `{"attempt":1}`}}, now)
			m.Reclaim(now)
		}
	}()
	defer func() { <-finished }()
	for range 100 {
		page, err := m.List(context.Background(), &OpsSystemLogFilter{PageSize: 10})
		require.NoError(t, err)
		for _, row := range page.Logs {
			require.Equal(t, "sample", row.Message)
			row.Extra["attempt"] = 2
		}
		_, err = m.Delete(context.Background(), &OpsSystemLogCleanupFilter{Component: "gateway"})
		require.NoError(t, err)
	}
}
