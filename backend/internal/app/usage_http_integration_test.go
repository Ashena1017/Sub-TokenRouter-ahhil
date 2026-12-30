//go:build integration

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_http_integration_test.go exercises the assembled realtime handler with
// isolated PostgreSQL and Redis stores. It drives scheduler reservations rather
// than seeding aggregate counts, so HTTP filtering observes their actual labels.

// TestDashboardProviderConcurrency shares a provider between two members and
// routes one member to a second provider. Only matching live slots contribute,
// regardless of the requested page, queued work, releases or provider deletion.
func TestDashboardProviderConcurrency(t *testing.T) {
	ctx := t.Context()
	fixture := newDatabaseFixture(t)
	providers := providerpostgres.NewProviderStore(fixture.client, fixture.db, providerpostgres.ProviderStoreOptions{})
	slots := provideConcurrencyCache(rediscontainer.New(t), &config.Config{})
	concurrency := provideConcurrency(slots, &config.Config{})
	defer concurrency.Stop()
	handler := provideDashboardHTTP(nil, timezone.NewCalendar(time.UTC), providers, slots, nil)
	router := gin.New()
	router.GET("/realtime", handler.GetRealtimeMetrics)
	readTotal := func(query string) int {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/realtime?"+query, nil)
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code)
		var envelope struct {
			Data map[string]*int `json:"data"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
		require.NotNil(t, envelope.Data["active_requests"])
		return *envelope.Data["active_requests"]
	}
	require.Zero(t, readTotal(""))

	createProvider := func(name string, schedulable bool) int64 {
		t.Helper()
		row, err := fixture.client.Provider.Create().
			SetName(name).
			SetPlatform("openai").
			SetType("apikey").
			SetCredentials(map[string]any{}).
			SetConcurrency(10).
			SetSchedulable(schedulable).
			Save(ctx)
		require.NoError(t, err)
		return row.ID
	}
	first := createProvider("first", true)
	paused := createProvider("paused", false)
	acquire := func(providerID, actorID, groupID int64, requestID string) func() {
		t.Helper()
		access := apikey.NewTaskAccessSnapshot(actorID, actorID+100, new(int64(99)), nil)
		access.PayerUserID = 10
		access.TeamID = new(int64(8))
		requestCtx := apikey.WithAccessSnapshot(ctx, access)
		requestCtx = context.WithValue(requestCtx, telemetry.RequestID, requestID)
		entry, _ := gin.CreateTestContext(httptest.NewRecorder())
		entry.Request = httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/v1/responses", nil)
		gatewayhttp.SetOpsRequestContext(entry, "client-model", true)
		gatewayhttp.SetOpsEndpointContext(entry, "", int16(usage.RequestTypeStream))
		plan := routing.Plan(routing.PlanInput{GroupID: &groupID, RequestedModel: "redirected-model"})
		selection := requeststate.WithRoutePlan(entry.Request.Context(), plan)
		slot, err := concurrency.AcquireProviderSlot(selection, providerID, 10)
		require.NoError(t, err)
		require.True(t, slot.Acquired)
		return slot.ReleaseFunc
	}
	releaseFirst := acquire(first, 42, 7, "first-a")
	defer releaseFirst()
	releaseSecond := acquire(first, 43, 9, "first-b")
	defer releaseSecond()
	defer acquire(paused, 42, 7, "paused-a")()
	queued, err := slots.IncrementProviderWaitCount(ctx, first, 10)
	require.NoError(t, err)
	require.True(t, queued)
	counts, err := slots.GetProviderConcurrencyBatch(ctx, []int64{first, paused})
	require.NoError(t, err)
	require.Equal(t, 3, counts[first]+counts[paused])
	require.Equal(t, counts[first]+counts[paused], readTotal(""))
	require.Equal(t, 3, readTotal("request_source=all&team_id=8"))
	require.Equal(t, 2, readTotal("user_id=42&group_id=7&page=99&page_size=1"))
	require.Equal(t, 2, readTotal("user_id=42&group_id=7&page=1&page_size=100"))
	require.Equal(t, 2, readTotal(fmt.Sprintf("provider_id=%d", first)))
	require.Equal(t, 1, readTotal(fmt.Sprintf("provider_id=%d&user_id=42", first)))
	require.Equal(t, 1, readTotal("api_key_id=143&group_id=9&team_id=8&model=client-model&request_type=stream&billing_type=0&native_compaction_v2=false"))
	require.Equal(t, 1, readTotal("request_id=first-a"))
	for _, query := range []string{"user_id=10", "user_id=42&group_id=9", "group_id=99", "model=redirected-model", "stream=false", "request_source=system"} {
		require.Zero(t, readTotal(query), query)
	}

	require.NoError(t, fixture.client.Provider.DeleteOneID(paused).Exec(ctx))
	require.Zero(t, readTotal(fmt.Sprintf("provider_id=%d", paused)))
	require.Equal(t, 1, readTotal("user_id=42"))
	require.Equal(t, 2, readTotal(""))
	releaseFirst()
	require.Zero(t, readTotal("user_id=42"))
	require.Equal(t, 1, readTotal(""))
	releaseSecond()
	require.Zero(t, readTotal(""))
}
