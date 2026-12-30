package httpapi

import (
	"context"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
)

// request_resources.go counts active gateway requests independently of body
// size. The outer middleware holds a process slot until the handler returns.
// After authentication, tenant middleware associates the same lease with the
// API key owner so different keys share that user's concurrent request count.
//
// Process slot samples use the same lock as admission and release. A request
// with a tenant reservation still occupies just one process slot, even when it
// is waiting for a provider. Each sample belongs to the caller and remains
// stable while other requests enter or leave the gateway.

// RequestResourceOptions supplies process and per-user request limits.
// Zero MaxConcurrent disables admission for alternate assemblies and tests.
type RequestResourceOptions struct {
	MaxConcurrent int // admitted HTTP request limit
	MaxPerTenant  int // concurrent authenticated user limit
}

// RequestResources shares process capacity across every registered gateway alias.
type RequestResources struct {
	options RequestResourceOptions // immutable capacity configuration
	mu      sync.Mutex             // serializes counters and lease updates
	active  int                    // live HTTP request count
	tenants map[int64]int          // active requests by authenticated user
}

// resourceLease owns one request's reservations until its middleware returns.
// Resource counters and all fields below are accessed under owner.mu; close
// returns reservations once even when cleanup is invoked along multiple paths.
type resourceLease struct {
	owner  *RequestResources // shared request resource accountant
	tenant int64             // authenticated user or zero
	closed bool              // reservation already returned
}

// resourceContextKey keeps request resource state private to gateway admission middleware.
type resourceContextKey struct{}

// NewRequestResources creates shared process and per-user request counters.
// Callers validate positive limits before construction. Zero MaxConcurrent
// selects pass-through operation for assemblies that do not configure admission.
//
// @project-doc docs/architecture/gateway_request_lifecycle.md#request_resource_admission
func NewRequestResources(options RequestResourceOptions) *RequestResources {
	return &RequestResources{options: options, tenants: make(map[int64]int)}
}

// ActiveRequests returns a snapshot of the gateway requests holding process
// slots, including open WebSockets. A nil receiver or disabled admission
// returns nil so callers can distinguish missing accounting from an idle gateway.
func (resources *RequestResources) ActiveRequests() *int {
	if resources == nil || resources.options.MaxConcurrent <= 0 {
		return nil
	}
	resources.mu.Lock()
	defer resources.mu.Unlock()
	return new(resources.active)
}

// Middleware holds one process request slot until the downstream chain returns.
// Requests over the configured count receive a retryable response before
// body consumption begins. The lease connects tenant binding to cleanup.
func (resources *RequestResources) Middleware(c *gin.Context) {
	if resources == nil || resources.options.MaxConcurrent <= 0 {
		c.Next()
		return
	}
	resources.mu.Lock()
	if resources.active >= resources.options.MaxConcurrent {
		resources.mu.Unlock()
		abortRequestCapacity(c)
		return
	}
	resources.active++
	resources.mu.Unlock()
	lease := &resourceLease{owner: resources}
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
func (resources *RequestResources) TenantMiddleware(c *gin.Context) {
	lease, _ := c.Request.Context().Value(resourceContextKey{}).(*resourceLease)
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	if lease == nil || !ok || key == nil || key.UserID <= 0 {
		c.Next()
		return
	}
	resources.mu.Lock()
	if lease.tenant != 0 {
		resources.mu.Unlock()
		c.Next()
		return
	}
	if resources.options.MaxPerTenant > 0 && resources.tenants[key.UserID] >= resources.options.MaxPerTenant {
		resources.mu.Unlock()
		abortRequestCapacity(c)
		return
	}
	lease.tenant = key.UserID
	resources.tenants[lease.tenant]++
	resources.mu.Unlock()
	c.Next()
}

// close releases the process and tenant slots exactly once, including when
// authentication fails or the downstream handler exits after cancellation.
func (l *resourceLease) close() {
	r := l.owner
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	r.active--
	if l.tenant != 0 {
		r.tenants[l.tenant]--
		if r.tenants[l.tenant] == 0 {
			delete(r.tenants, l.tenant)
		}
	}
}

// abortRequestCapacity returns a retryable response when all slots are held.
func abortRequestCapacity(c *gin.Context) {
	c.Header("Retry-After", "1")
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "overloaded_error", "code": "gateway_capacity_exhausted", "message": "Gateway request capacity is temporarily full"}})
}
