package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
)

// maintenance_readiness_test.go checks authenticated readiness against isolated
// dependency responses. No application lifecycle is started: the SQL mock and
// in-memory Redis fixture prove failure gates without starting a repair worker
// or loading a deployed configuration.

// TestManagedReadinessDependencyGates varies storage and billing readiness independently.
// Missing capabilities must reveal no dependency state, and each failed dependency
// must prevent a successful readiness response even when the HTTP handler exists.
func TestManagedReadinessDependencyGates(t *testing.T) {
	for _, scenario := range []struct {
		name          string // dependency gate scenario
		token         string // supplied readiness capability
		databaseError bool   // simulated database outage
		cacheError    bool   // simulated Redis outage
		queryError    bool   // simulated missing billing schema
		ready         bool   // simulated billing prerequisite result
		status        int    // expected HTTP status
	}{
		{name: "unauthorized", status: 404},
		{name: "database unavailable", token: "fixture", databaseError: true, status: 503},
		{name: "cache unavailable", token: "fixture", cacheError: true, status: 503},
		{name: "billing query fails", token: "fixture", queryError: true, status: 503},
		{name: "billing prerequisite missing", token: "fixture", status: 503},
		{name: "ready", token: "fixture", ready: true, status: 200},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Setenv("TOKENROUTER_READY_TOKEN", "fixture")
			db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			redisServer := miniredis.RunT(t)
			cache := redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
			defer func() { _ = cache.Close() }()
			if scenario.token != "" {
				ping := mock.ExpectPing()
				if scenario.databaseError {
					ping.WillReturnError(errors.New("database fixture failure"))
				}
				if scenario.cacheError {
					redisServer.SetError("ERR fixture unavailable")
				}
				if !scenario.databaseError && !scenario.cacheError {
					query := mock.ExpectQuery("SELECT")
					if scenario.queryError {
						query.WillReturnError(errors.New("billing fixture failure"))
					} else {
						query.WillReturnRows(sqlmock.NewRows([]string{"ready"}).AddRow(scenario.ready))
					}
				}
			}
			server := &http.Server{Handler: http.NotFoundHandler()}
			installManagedMaintenance(server, lifecycle.New(), db, cache)
			request := httptest.NewRequest(http.MethodGet, "/__tokenrouter/ready", nil)
			request.Header.Set("X-Update-Token", scenario.token)
			response := httptest.NewRecorder()
			server.Handler.ServeHTTP(response, request)
			require.Equal(t, scenario.status, response.Code, response.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
