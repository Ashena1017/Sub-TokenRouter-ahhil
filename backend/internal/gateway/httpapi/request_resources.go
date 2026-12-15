package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// request_resources.go accounts for concurrent gateway requests and their body
// working sets. One lease follows an HTTP request through upload, parsing,
// upstream waiting, and downstream delivery. Body readers grow that lease as
// decoded bytes arrive, and handler completion releases it on every exit path.
//
// Large requests have separate count limits so a burst cannot occupy every
// ordinary request slot. Parsing also uses a small cancellable semaphore;
// network waiting never owns a parsing slot. All lease counters change under
// one mutex, making promotion and release atomic. Tenant counters use the
// authenticated user, so multiple keys share the same allowance.

// RequestResourceOptions supplies per-process request and body working-set limits.
// Zero MaxConcurrent disables accounting for alternate assemblies and test fixtures.
// WorkingSetBytes includes a threefold allowance for body storage and conversion.
type RequestResourceOptions struct {
	MaxConcurrent   int   // admitted HTTP request limit
	MaxPerTenant    int   // concurrent authenticated user limit
	WorkingSetBytes int64 // estimated body working-set bytes
	LargeConcurrent int   // requests above eight MiB
	HugeConcurrent  int   // requests above thirty-two MiB
	ParseConcurrent int   // active large-body parsing tasks
}

// RequestResources shares process capacity across every registered gateway alias.
type RequestResources struct {
	// mu serializes active, large, huge, bytes, largeBytes and tenants with each
	// lease update. options stays immutable, and parsers independently coordinates
	// cancellable CPU admission after a body has finished uploading.
	options    RequestResourceOptions // immutable capacity configuration
	mu         sync.Mutex             // lease accounting serialization
	active     int                    // live HTTP request count
	large      int                    // admitted large body count
	huge       int                    // admitted huge body count
	bytes      int64                  // reserved body working-set bytes
	largeBytes int64                  // reserved large-body working-set bytes
	tenants    map[int64]int          // active requests by authenticated user
	parsers    chan struct{}          // bounded large-body parsing slots
}

// resourceLease owns one request's reservations until its middleware returns.
// Resource counters and all fields below are accessed under owner.mu; close
// returns reservations once even when cleanup is invoked along multiple paths.
type resourceLease struct {
	owner     *RequestResources // shared request resource accountant
	bytes     int64             // reserved working-set bytes
	bodyBytes int64             // largest decoded body observed
	tenant    int64             // authenticated user or zero
	closed    bool              // reservation already returned
}

// resourceContextKey keeps request resource state private to gateway body readers.
type resourceContextKey struct{}

// requestCapacityError marks temporary resource pressure for HTTP 503 responses.
type requestCapacityError struct{}

// Error describes temporary process pressure without exposing request content.
func (*requestCapacityError) Error() string { return "Gateway request capacity is temporarily full" }

// NewRequestResources creates shared counters and a bounded parsing semaphore.
// Callers validate positive limits before construction. Zero MaxConcurrent
// selects pass-through operation for assemblies that do not configure admission.
//
// @project-doc docs/architecture/gateway_request_lifecycle.md#request_resource_admission
func NewRequestResources(options RequestResourceOptions) *RequestResources {
	return &RequestResources{options: options, tenants: make(map[int64]int), parsers: make(chan struct{}, max(1, options.ParseConcurrent))}
}

// Middleware holds one process request slot until the downstream chain returns.
// Admission and deferred release use the same mutex as body promotions, so a
// cancelled request cannot retain a partial reservation. Requests over the
// configured count receive a retryable response before body consumption begins.
// The lease is installed in context for repeated body reads to charge their
// maximum live size rather than adding the same bytes on each pass.
func (r *RequestResources) Middleware(c *gin.Context) {
	if r == nil || r.options.MaxConcurrent <= 0 {
		c.Next()
		return
	}
	r.mu.Lock()
	if r.active >= r.options.MaxConcurrent {
		r.mu.Unlock()
		abortRequestCapacity(c, &requestCapacityError{})
		return
	}
	r.active++
	r.mu.Unlock()
	lease := &resourceLease{owner: r}
	defer lease.close()
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), resourceContextKey{}, lease))
	c.Next()
}

// TenantMiddleware binds a request lease after API-key authentication succeeds.
// Multiple keys owned by a user share the limit. It leaves anonymous fixtures
// untouched and releases tenant capacity with the outer request lease.
// Admission checks and tenant binding share the process mutex, so concurrent
// keys cannot oversubscribe their owner between checking and incrementing.
// Repeated middleware entry uses the already bound identity; final handler
// cleanup removes the counter when that user's last admitted request exits.
func (r *RequestResources) TenantMiddleware(c *gin.Context) {
	lease, _ := c.Request.Context().Value(resourceContextKey{}).(*resourceLease)
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	if lease == nil || !ok || key == nil || key.UserID <= 0 {
		c.Next()
		return
	}
	r.mu.Lock()
	if lease.tenant != 0 {
		r.mu.Unlock()
		c.Next()
		return
	}
	if r.options.MaxPerTenant > 0 && r.tenants[key.UserID] >= r.options.MaxPerTenant {
		r.mu.Unlock()
		abortRequestCapacity(c, &requestCapacityError{})
		return
	}
	lease.tenant = key.UserID
	r.tenants[lease.tenant]++
	r.mu.Unlock()
	c.Next()
}

// reserveBody grows a request's working set and promotes its size class.
// A threefold byte allowance covers body storage, buffer growth and a conversion
// copy; this is accounting, not a heap measurement. All constraints are checked
// before counters change, so rejected growth leaves the prior reservation
// intact for deferred cleanup. Repeated reads of immutable body storage charge
// only the greatest observed size and retain admission through upstream waiting.
func (l *resourceLease) reserveBody(size int64) error {
	if l == nil {
		return nil
	}
	r := l.owner
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.closed {
		return context.Canceled
	}
	if size <= l.bodyBytes {
		return nil
	}
	// Size classes separate routine JSON from increasingly expensive conversion work.
	const large = 8 << 20
	const huge = 32 << 20
	promoteLarge := l.bodyBytes <= large && size > large
	promoteHuge := l.bodyBytes <= huge && size > huge
	largeGrowth := int64(0)
	if size > large {
		largeGrowth = size * 3
		if l.bodyBytes > large {
			largeGrowth -= l.bytes
		}
	}
	// Reject growth atomically so a rejected promotion cannot consume another
	// class's slot or leave bytes unaccounted for during handler cleanup.
	if r.largeBytes+largeGrowth > min(r.options.WorkingSetBytes, int64(4<<30)) || size > r.options.WorkingSetBytes/3 || r.bytes+size*3-l.bytes > r.options.WorkingSetBytes ||
		(promoteLarge && r.large >= r.options.LargeConcurrent) ||
		(promoteHuge && r.huge >= r.options.HugeConcurrent) {
		return &requestCapacityError{}
	}
	r.largeBytes += largeGrowth
	r.bytes += size*3 - l.bytes
	l.bytes = size * 3
	l.bodyBytes = size
	if promoteLarge {
		r.large++
	}
	if promoteHuge {
		r.huge++
	}
	return nil
}

// close returns all reservations once after the request handler has stopped.
// Parsing and body readers run within that handler lifetime. Clearing the
// tenant entry at zero bounds map growth as different users finish requests.
// The closed flag and every decrement share the admission mutex, so repeated
// cleanup cannot return another request's quota. Size-class counters use the
// greatest successfully admitted body size; a rejected promotion contributes
// no extra bytes or class membership to release.
func (l *resourceLease) close() {
	r := l.owner
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	r.active--
	r.bytes -= l.bytes
	if l.bodyBytes > 8<<20 {
		r.largeBytes -= l.bytes
		r.large--
	}
	if l.bodyBytes > 32<<20 {
		r.huge--
	}
	if l.tenant != 0 {
		r.tenants[l.tenant]--
		if r.tenants[l.tenant] == 0 {
			delete(r.tenants, l.tenant)
		}
	}
}

// reserveRequestBody charges decoded storage to an optional request lease.
// Callers invoke it before retaining newly read bytes or an expanded normalized
// body. Requests outside the configured gateway carry no lease and pass through.
func reserveRequestBody(ctx context.Context, size int64) error {
	lease, _ := ctx.Value(resourceContextKey{}).(*resourceLease)
	return lease.reserveBody(size)
}

// acquireBodyParser waits cancellably for CPU capacity after a large upload.
// It returns an idempotent release callback, which callers invoke before
// network forwarding. Queue time is recorded separately from parsing work;
// a cancelled waiter never consumes a slot or starts a later parse.
// A grant racing with cancellation is checked again before returning to the
// caller and immediately returned when unused. Small bodies bypass this lane
// so large-body CPU queues cannot directly block their validation work.
func acquireBodyParser(ctx context.Context, size int) (func(), error) {
	lease, _ := ctx.Value(resourceContextKey{}).(*resourceLease)
	if lease == nil || size <= 8<<20 {
		return func() {}, nil
	}
	start := time.Now()
	defer func() { timing.ObserveSubstage(ctx, "body_parse_queue", time.Since(start)) }()
	select {
	case lease.owner.parsers <- struct{}{}:
		release := sync.OnceFunc(func() { <-lease.owner.parsers })
		// Cancellation may become visible at the same time as a slot grant.
		// Return that unused slot before letting the cancelled request exit.
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// abortRequestCapacity writes one retryable response for temporary capacity errors.
// Other body errors remain with their endpoint's existing protocol handler.
// Call this before endpoint-specific error output so responses stay single-valued.
func abortRequestCapacity(c *gin.Context, err error) bool {
	capacity, ok := errors.AsType[*requestCapacityError](err)
	if !ok {
		return false
	}
	c.Header("Retry-After", "1")
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "overloaded_error", "code": "gateway_capacity_exhausted", "message": capacity.Error()}})
	return true
}
