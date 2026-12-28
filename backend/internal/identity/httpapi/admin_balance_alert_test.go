package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// admin_balance_alert_test.go checks administrator wallet settings through the
// registered HTTP handlers. The fixture records only user identifiers and
// thresholds so assertions distinguish the fixed response destination from
// user-supplied JSON and rejected submissions.

// balanceAlertAdmin supplies private thresholds without loading any user profile fields.
type balanceAlertAdmin struct {
	UserAdministration                   // Unused administrative service operations.
	thresholds         map[int64]float64 // Administrator thresholds by user.
}

// GetUserBalanceAlert returns the fixture threshold or a simulated missing account error.
func (admin *balanceAlertAdmin) GetUserBalanceAlert(_ context.Context, userID int64) (float64, error) {
	if userID == 404 {
		return 0, billing.ErrUserNotFound
	}
	return admin.thresholds[userID], nil
}

// SetUserBalanceAlert records the requested account and its replacement threshold.
func (admin *balanceAlertAdmin) SetUserBalanceAlert(_ context.Context, userID int64, threshold float64) error {
	admin.thresholds[userID] = threshold
	return nil
}

// TestAdminBalanceAlertSettings checks a complete configure, read and disable
// sequence. Invalid inputs must leave stored values intact and an injected
// destination must never replace the administrator mailbox.
func TestAdminBalanceAlertSettings(test *testing.T) {
	admin := &balanceAlertAdmin{thresholds: make(map[int64]float64)}
	router := gin.New()
	RegisterUserManagementRoutes(router.Group("/api/v1/admin"), newAdminUserTestHandler(admin), &UserAttributeHandler{})
	request := func(method, id, body string, status int) string {
		test.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/v1/admin/users/"+id+"/balance-alert", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		require.Equal(test, status, recorder.Code, recorder.Body.String())
		return recorder.Body.String()
	}
	request(http.MethodGet, "404", "", http.StatusNotFound)
	request(http.MethodGet, "0", "", http.StatusBadRequest)
	require.Contains(test, request(http.MethodGet, "7", "", http.StatusOK), `"enabled":false`)
	for _, body := range []string{
		`{}`, `{"enabled":null}`, `{"enabled":true}`, `{"enabled":true,"threshold":0}`,
		`{"enabled":true,"threshold":-1}`, `{"enabled":true,"threshold":0.000000001}`,
		`{"enabled":true,"threshold":1000000000000}`, `{"enabled":true,"threshold":"nan"}`,
	} {
		request(http.MethodPut, "7", body, http.StatusBadRequest)
	}
	require.Empty(test, admin.thresholds)
	request(http.MethodPut, "7", `{"enabled":true,"threshold":1.00000001,"recipient_email":"user@example.invalid"}`, http.StatusOK)
	require.Equal(test, map[int64]float64{7: 1.00000001}, admin.thresholds)
	body := request(http.MethodGet, "7", "", http.StatusOK)
	require.Contains(test, body, `"recipient_email":"973225184@qq.com"`)
	require.Contains(test, body, `"enabled":true`)
	require.NotContains(test, body, "user@example.invalid")
	request(http.MethodPut, "7", `{"enabled":false,"threshold":5}`, http.StatusOK)
	require.Zero(test, admin.thresholds[7])
}
