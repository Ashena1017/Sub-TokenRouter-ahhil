package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// system_log_memory.go retains diagnostic system logs in classified segments.
// Producers append prepared batches and readers snapshot segment references;
// published rows are immutable, so filtering and JSON decoding happen outside
// the writer lock. Billing, orders, and the audit repository have independent
// storage and never enter this diagnostic retention policy.
//
// Time and capacity checks share one reclamation routine. Expired segments are
// dropped on the periodic sink tick; capacity pressure drops whole segments
// until the low watermark is reached. Entry count also bounds object overhead.
// Queries have their own concurrency limit and context deadline so expensive
// searches cannot accumulate unbounded scans alongside gateway traffic.

// SystemLogMemory owns immutable diagnostic batches and their retention limits.
type SystemLogMemory struct {
	// mu protects segments, bytes, entries, reclaimed and nextID together. Query
	// snapshots retain immutable rows after unlocking; maximum and queries remain
	// fixed for the lifetime of the constructed store.
	mu        sync.Mutex         // segment publication and reclamation lock
	segments  []systemLogSegment // retained immutable batches
	bytes     int64              // estimated retained payload bytes
	entries   int                // retained diagnostic entry count
	reclaimed uint64             // expired or capacity-reclaimed row count
	maximum   int64              // configured byte budget
	nextID    int64              // process-local increasing row identity
	queries   chan struct{}      // concurrent diagnostic query slots
}

// systemLogSegment groups one category's immutable rows with a shared expiry.
type systemLogSegment struct {
	rows    []memorySystemLog // prepared immutable log records
	bytes   int64             // estimated segment memory charge
	expires time.Time         // segment expiration deadline
}

// memorySystemLog pairs process-local identity with a prepared log record.
type memorySystemLog struct {
	id    int64                   // process-local log identifier
	input OpsInsertSystemLogInput // immutable prepared log fields
}

// NewSystemLogMemory constructs an empty store with a positive byte limit.
// The store allocates rows on demand, and callers drive periodic reclamation
// through Reclaim. Two concurrent queries can scan immutable segment snapshots.
//
// @project-doc docs/operations/observability_and_data_lifecycle.md#memory_diagnostics
func NewSystemLogMemory(maximum int64) *SystemLogMemory {
	return &SystemLogMemory{maximum: max(1, maximum), queries: make(chan struct{}, 2)}
}

// Append publishes a classified batch and reclaims capacity under one lock.
// Input rows become immutable after this call; the sink already owns their
// strings and metadata. Rows exceeding the total budget are discarded, and
// each append is limited by both payload bytes and retained entry count.
// Separate expiry classes prevent short-lived access observations from keeping
// errors alive or causing error diagnostics to expire on the access schedule.
func (m *SystemLogMemory) Append(inputs []*OpsInsertSystemLogInput, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var classes [3]systemLogSegment
	for _, input := range inputs {
		if input == nil {
			continue
		}
		charge := memorySystemLogSize(*input)
		// An individual diagnostic cannot consume most of the store and evict
		// all other request evidence; oversized observations are omitted from retention.
		if charge > m.maximum/4 {
			continue
		}
		class, ttl := 1, 2*time.Hour
		if strings.Contains(strings.ToLower(input.Component), "http.access") {
			class, ttl = 0, 30*time.Minute
		}
		if isLongLivedSystemLog(input) {
			class, ttl = 2, 24*time.Hour
		}
		m.nextID++
		classes[class].rows = append(classes[class].rows, memorySystemLog{id: m.nextID, input: *input})
		classes[class].bytes += charge
		classes[class].expires = now.Add(ttl)
	}
	for _, segment := range classes {
		if len(segment.rows) == 0 {
			continue
		}
		m.segments = append(m.segments, segment)
		m.bytes += segment.bytes
		m.entries += len(segment.rows)
	}
	// Ordinary appends do not rescan every retained segment. Capacity pressure
	// triggers reclamation here, while the sink timer handles age-based expiry.
	if m.bytes >= m.maximum*3/4 || m.entries >= 200000 {
		m.reclaim(now)
	}
}

// Reclaim removes expired segments and applies capacity hysteresis atomically.
// It is safe to call alongside appends and queries. Existing query snapshots
// remain valid until their bounded scans complete and release those references.
func (m *SystemLogMemory) Reclaim(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reclaim(now)
}

// reclaim compacts retained segments while its caller holds mu exclusively.
// Expiry is evaluated first. Reaching either the byte or entry high watermark
// then removes oldest complete segments until both low watermarks are met.
// Hysteresis amortizes reclamation across batches, while clearing discarded
// slice elements releases their references even when slice capacity is reused.
// The same operation serves timer and append triggers so they cannot race.
func (m *SystemLogMemory) reclaim(now time.Time) {
	m.segments = slices.DeleteFunc(m.segments, func(segment systemLogSegment) bool {
		if now.Before(segment.expires) {
			return false
		}
		m.bytes -= segment.bytes
		m.entries -= len(segment.rows)
		m.reclaimed += uint64(len(segment.rows))
		return true
	})
	// Entry count bounds per-row overhead even when messages are very small.
	if m.bytes < m.maximum*3/4 && m.entries < 200000 {
		return
	}
	cut := 0
	for cut < len(m.segments) && (m.bytes > m.maximum*3/5 || m.entries > 160000) {
		m.bytes -= m.segments[cut].bytes
		m.entries -= len(m.segments[cut].rows)
		m.reclaimed += uint64(len(m.segments[cut].rows))
		cut++
	}
	m.segments = slices.Delete(m.segments, 0, cut)
}

// List returns a bounded page of matching diagnostic observations, newest first.
// The caller owns decoded result rows. Query admission is cancellable, and a
// three-second deadline covers both waiting and scanning to bound retention
// of old segments after the writer has reclaimed them from the live store.
// The snapshot copies segment descriptors under the publication lock, then
// scans their immutable rows outside it. Result identities and decoded metadata
// belong to the caller, while the retained store continues accepting new batches.
func (m *SystemLogMemory) List(ctx context.Context, filter *OpsSystemLogFilter) (*OpsSystemLogList, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	select {
	case m.queries <- struct{}{}:
		defer func() { <-m.queries }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if filter == nil {
		filter = &OpsSystemLogFilter{}
	}
	m.mu.Lock()
	segments := slices.Clone(m.segments)
	m.mu.Unlock()
	page, size := max(1, filter.Page), min(200, max(1, filter.PageSize))
	if page > 1000000 {
		return nil, fmt.Errorf("system log page is too large")
	}
	matches := make([]*memorySystemLog, 0, size)
	total := 0
	// Scan immutable rows outside the publication lock. Context checks bound
	// obsolete snapshot lifetime even when a broad filter matches every entry.
	queryMatch := systemLogQueryMatcher(filter.Query)
	for _, segment := range segments {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for index := range segment.rows {
			if index%32 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			row := &segment.rows[index]
			if !memorySystemLogMatches(row.input, filter, queryMatch) {
				continue
			}
			total++
			matches = append(matches, row)
		}
	}
	slices.SortFunc(matches, func(a, b *memorySystemLog) int {
		if cmp := b.input.CreatedAt.Compare(a.input.CreatedAt); cmp != 0 {
			return cmp
		}
		if a.id > b.id {
			return -1
		}
		if a.id < b.id {
			return 1
		}
		return 0
	})
	start := min(len(matches), (page-1)*size)
	end := min(len(matches), start+size)
	result := &OpsSystemLogList{Logs: make([]*OpsSystemLog, 0, end-start), Total: total, Page: page, PageSize: size}
	for _, row := range matches[start:end] {
		input := row.input
		var extra map[string]any
		// Malformed optional metadata does not hide the searchable scalar fields;
		// callers still receive the message, identities, severity, and observation time.
		if err := json.Unmarshal([]byte(input.ExtraJSON), &extra); err != nil {
			extra = nil
		}
		result.Logs = append(result.Logs, &OpsSystemLog{ID: row.id, CreatedAt: input.CreatedAt, Host: input.Host, Level: input.Level, Component: input.Component, Message: input.Message, RequestID: input.RequestID, ClientRequestID: input.ClientRequestID, UserID: cloneSystemLogID(input.UserID), APIKeyID: cloneSystemLogID(input.APIKeyID), ProviderID: cloneSystemLogID(input.ProviderID), Platform: input.Platform, Model: input.Model, Extra: extra})
	}
	return result, ctx.Err()
}

// memorySystemLogMatches applies scalar and compiled text filters to prepared rows.
// Request identifiers can match either local or external correlation fields.
// Time windows remain half-open, and nonpositive identity filters are ignored.
func memorySystemLogMatches(row OpsInsertSystemLogInput, filter *OpsSystemLogFilter, query func(string) bool) bool {
	if filter.StartTime != nil && !filter.StartTime.IsZero() && row.CreatedAt.Before(*filter.StartTime) {
		return false
	}
	if filter.EndTime != nil && !filter.EndTime.IsZero() && !row.CreatedAt.Before(*filter.EndTime) {
		return false
	}
	for _, pair := range [][2]string{{filter.Host, row.Host}, {strings.ToLower(filter.Level), row.Level}, {filter.Component, row.Component}, {filter.ClientRequestID, row.ClientRequestID}, {filter.Platform, row.Platform}, {filter.Model, row.Model}} {
		if strings.TrimSpace(pair[0]) != "" && strings.TrimSpace(pair[0]) != pair[1] {
			return false
		}
	}
	if id := strings.TrimSpace(filter.RequestID); id != "" && id != row.RequestID && id != row.ClientRequestID {
		return false
	}
	for _, pair := range [][2]*int64{{filter.UserID, row.UserID}, {filter.APIKeyID, row.APIKeyID}, {filter.ProviderID, row.ProviderID}} {
		if pair[0] != nil && *pair[0] > 0 && (pair[1] == nil || *pair[0] != *pair[1]) {
			return false
		}
	}
	return query(row.Message) || query(row.RequestID) || query(row.ClientRequestID) || query(row.ExtraJSON)
}

// Delete removes matching diagnostics while leaving durable audit records intact.
// A nonempty filter is required. The caller writes its administrative audit
// after successful return; filtering and segment replacement share the append lock.
// Each modified segment receives a fresh row slice, allowing already running
// queries to finish against their earlier snapshot. This administrative action
// changes live retention counters together with the rows, and it does not
// attempt to delete independent persistent audit evidence.
func (m *SystemLogMemory) Delete(ctx context.Context, filter *OpsSystemLogCleanupFilter) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if filter == nil {
		return 0, fmt.Errorf("cleanup requires at least one filter condition")
	}
	f := &OpsSystemLogFilter{StartTime: filter.StartTime, EndTime: filter.EndTime, Host: filter.Host, Level: filter.Level, Component: filter.Component, RequestID: filter.RequestID, ClientRequestID: filter.ClientRequestID, UserID: filter.UserID, APIKeyID: filter.APIKeyID, ProviderID: filter.ProviderID, Platform: filter.Platform, Model: filter.Model, Query: filter.Query}
	if (f.StartTime == nil || f.StartTime.IsZero()) && (f.EndTime == nil || f.EndTime.IsZero()) && strings.TrimSpace(f.Host+f.Level+f.Component+f.RequestID+f.ClientRequestID+f.Platform+f.Model+f.Query) == "" &&
		(f.UserID == nil || *f.UserID <= 0) && (f.APIKeyID == nil || *f.APIKeyID <= 0) && (f.ProviderID == nil || *f.ProviderID <= 0) {
		return 0, fmt.Errorf("cleanup requires at least one filter condition")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var deleted int64
	queryMatch := systemLogQueryMatcher(f.Query)
	for index, segment := range m.segments {
		// Copy retained rows so in-flight query snapshots keep immutable batches
		// even when an administrator removes observations during their scan.
		rows := make([]memorySystemLog, 0, len(segment.rows))
		var removedBytes int64
		for _, row := range segment.rows {
			if memorySystemLogMatches(row.input, f, queryMatch) {
				deleted++
				removedBytes += memorySystemLogSize(row.input)
			} else {
				rows = append(rows, row)
			}
		}
		m.entries -= len(segment.rows) - len(rows)
		m.bytes -= removedBytes
		m.segments[index].rows = rows
		m.segments[index].bytes -= removedBytes
	}
	m.segments = slices.DeleteFunc(m.segments, func(segment systemLogSegment) bool { return len(segment.rows) == 0 })
	return deleted, nil
}

// memorySystemLogSize estimates retained strings and per-row storage overhead.
func memorySystemLogSize(input OpsInsertSystemLogInput) int64 {
	// Include conservative per-row space beyond retained string payload lengths.
	return int64(512 + len(input.Host) + len(input.Level) + len(input.Component) + len(input.Message) + len(input.RequestID) + len(input.ClientRequestID) + len(input.Platform) + len(input.Model) + len(input.ExtraJSON))
}

// Usage returns a consistent sample of live diagnostic retention accounting.
// It includes estimated bytes, the configured limit, current rows and cumulative
// expiry/capacity removals; in-flight query snapshots can temporarily retain reclaimed rows.
func (m *SystemLogMemory) Usage() (int64, int64, int, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bytes, m.maximum, m.entries, m.reclaimed
}

// cloneSystemLogID returns an independent optional identity for query callers.
// Nil remains absent; otherwise callers can change the returned scalar without
// altering the retained row observed by other concurrent queries.
func cloneSystemLogID(id *int64) *int64 {
	if id == nil {
		return nil
	}
	value := *id
	return &value
}

// isLongLivedSystemLog classifies warnings, failures and audit diagnostic copies.
func isLongLivedSystemLog(input *OpsInsertSystemLogInput) bool {
	if strings.Contains(strings.ToLower(input.Component), "audit") {
		return true
	}
	switch strings.ToLower(input.Level) {
	case "warn", "warning", "error", "fatal", "panic", "dpanic":
		return true
	default:
		return false
	}
}

// systemLogQueryMatcher compiles the indexed log search's case-insensitive LIKE
// pattern once per scan. Percent and underscore retain wildcard meaning;
// a backslash escapes the following character, matching the SQL search syntax.
func systemLogQueryMatcher(query string) func(string) bool {
	query = strings.TrimSpace(query)
	if query == "" {
		return func(string) bool { return true }
	}
	var pattern strings.Builder
	_, _ = pattern.WriteString("(?is)")
	escaped := false
	for _, char := range query {
		if escaped {
			_, _ = pattern.WriteString(regexp.QuoteMeta(string(char)))
			escaped = false
			continue
		}
		switch char {
		case '\\':
			escaped = true
		case '%':
			_, _ = pattern.WriteString(".*")
		case '_':
			_ = pattern.WriteByte('.')
		default:
			_, _ = pattern.WriteString(regexp.QuoteMeta(string(char)))
		}
	}
	if escaped {
		_, _ = pattern.WriteString(regexp.QuoteMeta("\\"))
	}
	compiled := regexp.MustCompile(pattern.String())
	return compiled.MatchString
}
