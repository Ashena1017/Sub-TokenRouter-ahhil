package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
)

// TestRequestResourcesReleaseAndPromotion exhausts independent body size classes.
// Failed promotions must retain their previous charge, and repeated cleanup must return every reserved resource exactly once.
func TestRequestResourcesReleaseAndPromotion(t *testing.T) {
	r := NewRequestResources(RequestResourceOptions{MaxConcurrent: 3750, MaxPerTenant: 3000, WorkingSetBytes: 1 << 30, LargeConcurrent: 2, HugeConcurrent: 1, ParseConcurrent: 1})
	a, b := &resourceLease{owner: r}, &resourceLease{owner: r}
	r.active = 2
	require.NoError(t, a.reserveBody(40<<20))
	require.NoError(t, b.reserveBody(9<<20))
	require.Error(t, b.reserveBody(40<<20))
	require.Equal(t, int64(49<<20)*3, r.bytes)
	a.close()
	a.close()
	require.NoError(t, b.reserveBody(40<<20))
	b.close()
	require.Zero(t, r.bytes)
	require.Zero(t, r.active)
	require.Zero(t, r.large)
	require.Zero(t, r.huge)
}

// TestRequestResourcesCancelledParser fills the CPU lane and cancels a queued task.
// Small requests remain independent, and cancellation must not leak a parser slot.
func TestRequestResourcesCancelledParser(t *testing.T) {
	r := NewRequestResources(RequestResourceOptions{ParseConcurrent: 1})
	ctx := context.WithValue(context.Background(), resourceContextKey{}, &resourceLease{owner: r})
	release, err := acquireBodyParser(ctx, 9<<20)
	require.NoError(t, err)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = acquireBodyParser(cancelled, 9<<20)
	require.ErrorIs(t, err, context.Canceled)
	small, err := acquireBodyParser(ctx, 1<<20)
	require.NoError(t, err)
	small()
	release()
	release()
	require.Empty(t, r.parsers)
}

// TestRequestResourcesHTTPAdmission holds one user's request while another arrives.
// The same user receives a retryable limit response, another user can proceed,
// and completing the held handler returns all process and tenant reservations.
func TestRequestResourcesHTTPAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRequestResources(RequestResourceOptions{MaxConcurrent: 2, MaxPerTenant: 1, WorkingSetBytes: 1 << 30, LargeConcurrent: 2, HugeConcurrent: 1, ParseConcurrent: 1})
	entered, release := make(chan struct{}), make(chan struct{})
	engine := gin.New()
	engine.Use(r.Middleware, func(c *gin.Context) {
		user := int64(1)
		if c.GetHeader("User") == "other" {
			user = 2
		}
		c.Set("api_key", &apikey.APIKey{UserID: user})
		c.Next()
	}, r.TenantMiddleware)
	engine.POST("/request", func(c *gin.Context) {
		_, err := ReadRequestBodyWithPrealloc(c.Request)
		if abortRequestCapacity(c, err) {
			return
		}
		if c.GetHeader("Hold") == "yes" {
			close(entered)
			<-release
		}
		c.Status(http.StatusNoContent)
	})
	first := httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`))
	first.Header.Set("Hold", "yes")
	finished := make(chan struct{})
	// Hold one live lease while synchronous requests exercise both tenant paths.
	// Joining the handler makes the final reservation checks independent of scheduling.
	go func() {
		defer close(finished)
		engine.ServeHTTP(httptest.NewRecorder(), first)
	}()
	<-entered
	blocked := httptest.NewRecorder()
	engine.ServeHTTP(blocked, httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`)))
	require.Equal(t, http.StatusServiceUnavailable, blocked.Code)
	require.Equal(t, "1", blocked.Header().Get("Retry-After"))
	other := httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`))
	other.Header.Set("User", "other")
	accepted := httptest.NewRecorder()
	engine.ServeHTTP(accepted, other)
	require.Equal(t, http.StatusNoContent, accepted.Code)
	close(release)
	<-finished
	require.Zero(t, r.active)
	require.Zero(t, r.bytes)
	require.Empty(t, r.tenants)
}
