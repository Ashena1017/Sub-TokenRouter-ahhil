package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
)

// request_resources.go accounts for concurrent gateway requests and their body
// working sets. One lease follows an HTTP request through upload, parsing,
// upstream waiting, and downstream delivery. Body readers grow that lease as
// decoded bytes arrive, and handler completion releases it on every exit path.
//
// Only bodies above thirty-two MiB need an additional request slot. All
// lease counters change under one mutex, making promotion and release atomic.
// Tenant counters use the authenticated user, so multiple keys share the same
// allowance. Parsing proceeds without a separate admission queue.

// hugeBodyThreshold marks the last decoded size charged only to the shared working set.
const hugeBodyThreshold = 32 << 20

// RequestResourceOptions supplies per-process request and body working-set limits.
// Zero MaxConcurrent disables accounting for alternate assemblies and test fixtures.
// WorkingSetBytes includes a threefold allowance for body storage and conversion.
type RequestResourceOptions struct {
	MaxConcurrent   int   // admitted HTTP request limit
	MaxPerTenant    int   // concurrent authenticated user limit
	WorkingSetBytes int64 // estimated body working-set bytes
	HugeConcurrent  int   // requests above thirty-two MiB
}

// RequestResources shares process capacity across every registered gateway alias.
type RequestResources struct {
	options RequestResourceOptions // immutable capacity configuration
	mu      sync.Mutex             // serializes counters and lease updates
	active  int                    // live HTTP request count
	huge    int                    // admitted huge body count
	bytes   int64                  // reserved body working-set bytes
	tenants map[int64]int          // active requests by authenticated user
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

// NewRequestResources creates shared request and working-set counters.
// Callers validate positive limits before construction. Zero MaxConcurrent
// selects pass-through operation for assemblies that do not configure admission.
//
// @project-doc docs/architecture/gateway_request_lifecycle.md#request_resource_admission
func NewRequestResources(options RequestResourceOptions) *RequestResources {
	return &RequestResources{options: options, tenants: make(map[int64]int)}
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
	promoteHuge := l.bodyBytes <= hugeBodyThreshold && size > hugeBodyThreshold
	if size > r.options.WorkingSetBytes/3 || (promoteHuge && r.huge >= r.options.HugeConcurrent) {
		return &requestCapacityError{}
	}
	charge := size * 3
	growth := charge - l.bytes
	if growth > r.options.WorkingSetBytes-r.bytes {
		return &requestCapacityError{}
	}
	r.bytes += growth
	l.bytes = charge
	l.bodyBytes = size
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
	if l.bodyBytes > hugeBodyThreshold {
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
