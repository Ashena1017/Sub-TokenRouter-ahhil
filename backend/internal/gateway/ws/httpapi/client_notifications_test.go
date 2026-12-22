package httpapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
)

// client_notifications_test.go checks WebSocket notification authorization,
// exact page-event names, frame boundaries, expansion, and affinity
// preservation. The tests use the private middleware principal and production
// session-hash resolver; public payer fields and request headers cannot enable
// a rollout.

// wsNotificationEvent supplies a complete goal record with opaque metadata for
// transport admission and authenticated actor selection fixtures.
const wsNotificationEvent = `{"type":"function_call_output","id":"fco_00000000000000000000000000000000","namespace":"agent","name":"goal_objective","output":"Receipt GOAL-fixture","internal_chat_message_metadata_passthrough":{"opaque":"keep"}}`

// notificationWSContext constructs a request context with an optional verified
// principal. A distinct payer and spoofable headers deliberately identify a
// rollout member, while the actor alone controls conversion eligibility.
func notificationWSContext(actor *identity.Principal) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.0.0")
	c.Request.Header.Set("X-User-Id", "1751")
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 1751, Concurrency: 1})
	if actor != nil {
		authctx.SetAuthenticatedPrincipal(c, *actor)
	}
	return c
}

// TestClientNotifications_AuthenticatedActor compares site-wide and rollout
// policies against private caller identities. Wrong credential kinds and
// payer-only identities preserve the exact original request bytes.
func TestClientNotifications_AuthenticatedActor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		global    bool
		ids       []int64
		actor     *identity.Principal
		converted bool
	}{
		{"global actor", true, nil, &identity.Principal{UserID: 8, CredentialKind: "api_key"}, true},
		{"rollout actor", false, []int64{1751}, &identity.Principal{UserID: 1751, CredentialKind: "api_key"}, true},
		{"disabled", false, nil, &identity.Principal{UserID: 1751, CredentialKind: "api_key"}, false},
		{"payer cannot select", false, []int64{1751}, &identity.Principal{UserID: 8, CredentialKind: "api_key"}, false},
		{"missing principal", true, nil, nil, false},
		{"jwt cannot select", true, nil, &identity.Principal{UserID: 1751, CredentialKind: "jwt"}, false},
		{"nonpositive actor", true, nil, &identity.Principal{UserID: 0, CredentialKind: "api_key"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotifications: tc.global, CodexClientNotificationUserIDs: tc.ids})
			body := []byte(`{"type":"response.create","model":"gpt-5.5","input":[` + wsNotificationEvent + `]}`)
			original := bytes.Clone(body)
			got, err := svc.NormalizeClientNotifications(notificationWSContext(tc.actor), body)
			require.NoError(t, err)
			require.Equal(t, original, body)
			if tc.converted {
				require.Equal(t, "assistant", gjson.GetBytes(got, "input.0.role").String())
				require.Contains(t, gjson.GetBytes(got, "input.0.content").String(), wsNotificationEvent)
			} else {
				require.Equal(t, original, got)
			}
		})
	}
}

// TestClientNotifications_FrameScope leaves non-request control frames intact
// and verifies that an omitted initial type follows the same notification
// rules as response.create. Real tool results remain paired by call_id.
func TestClientNotifications_FrameScope(t *testing.T) {
	svc := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotifications: true})
	c := notificationWSContext(&identity.Principal{UserID: 8, CredentialKind: "api_key"})
	for _, frameType := range []string{"session.update", "response.cancel", "extension.unknown"} {
		body := []byte(`{"type":"` + frameType + `","input":[` + wsNotificationEvent + `]}`)
		got, err := svc.NormalizeClientNotifications(c, body)
		require.NoError(t, err)
		require.Equal(t, body, got)
	}
	body := []byte(`{"input":[{"type":"function_call_output","call_id":"call_real","output":"tool-result"},` + wsNotificationEvent + `]}`)
	got, err := svc.NormalizeClientNotifications(c, body)
	require.NoError(t, err)
	require.Equal(t, gjson.GetBytes(body, "input.0").Raw, gjson.GetBytes(got, "input.0").Raw)
	require.Equal(t, "assistant", gjson.GetBytes(got, "input.1.role").String())
}

// TestClientNotifications_PageEventScope submits page events without any tool
// call or continuation context. Exact supported names retain complete metadata;
// disabled compatibility and associated call IDs retain the input bytes.
func TestClientNotifications_PageEventScope(t *testing.T) {
	for _, tc := range []struct {
		name      string // request scenario label
		eventName string // exact client event name
		namespace string // client event namespace
		extra     string // optional unexpected event member
		enabled   bool   // site-wide compatibility setting
		converted bool   // expected page-event conversion
	}{
		{name: "opened page", eventName: "codex_apps_open_page", namespace: "agent", enabled: true, converted: true},
		{name: "selected page", eventName: "codex_apps_selected_page_part_1_of_1", namespace: "agent", enabled: true, converted: true},
		{name: "disabled page", eventName: "codex_apps_open_page", namespace: "agent"},
		{name: "disabled selection", eventName: "codex_apps_selected_page_part_1_of_1", namespace: "agent"},
		{name: "first of two fragments", eventName: "codex_apps_selected_page_part_1_of_2", namespace: "agent", enabled: true, converted: true},
		{name: "second of two fragments", eventName: "codex_apps_selected_page_part_2_of_2", namespace: "agent", enabled: true, converted: true},
		{name: "other namespace", eventName: "codex_apps_open_page", namespace: "codex_app", enabled: true},
		{name: "call identifier", eventName: "codex_apps_open_page", namespace: "agent", extra: `,"call_id":null`, enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := `{"type":"function_call_output","id":"fco_00000000000000000000000000000000","namespace":"` + tc.namespace + `","name":"` + tc.eventName + `","output":"Selected page text <article>中文</article>","internal_chat_message_metadata_passthrough":{"sequence":9007199254740993,"opaque":{"keep":true}}` + tc.extra + `}`
			body := []byte(`{"type":"response.create","model":"gpt-6.1-sol","reasoning":{"effort":"xhigh"},"input":[` + notice + `]}`)
			original := bytes.Clone(body)
			svc := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotifications: tc.enabled})
			got, err := svc.NormalizeClientNotifications(notificationWSContext(&identity.Principal{UserID: 8, CredentialKind: "api_key"}), body)
			require.NoError(t, err)
			require.Equal(t, original, body)
			if !tc.converted {
				require.Equal(t, original, got)
				return
			}
			require.Equal(t, "assistant", gjson.GetBytes(got, "input.0.role").String())
			require.Contains(t, gjson.GetBytes(got, "input.0.content").String(), notice)
			require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(got, "model").String())
			require.Equal(t, "xhigh", gjson.GetBytes(got, "reasoning.effort").String())
		})
	}
}

// TestClientNotifications_Expansion keeps the original frame intact while
// wrapping an event whose converted message needs additional bytes.
func TestClientNotifications_Expansion(t *testing.T) {
	body := []byte(`{"type":"response.create","input":[` + wsNotificationEvent + `]}`)
	original := bytes.Clone(body)
	actor := &identity.Principal{UserID: 8, CredentialKind: "api_key"}
	service := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotifications: true})
	expanded, err := service.NormalizeClientNotifications(notificationWSContext(actor), body)
	require.NoError(t, err)
	require.Greater(t, len(expanded), len(body))
	require.Equal(t, original, body)
}

// TestClientNotifications_AffinityPreserved compares the actual session hash
// before and after conversion. Both explicit session identifiers and content
// fallback ignore these independent notification records, including a history
// without any user message.
func TestClientNotifications_AffinityPreserved(t *testing.T) {
	svc := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotifications: true})
	actor := &identity.Principal{UserID: 8, CredentialKind: "api_key"}
	for _, history := range []string{"", `{"role":"system","content":"system"},{"role":"user","content":"start task"},`} {
		for _, sessionID := range []string{"", "existing-session"} {
			body := []byte(`{"type":"response.create","model":"gpt-5.5","input":[` + history + wsNotificationEvent + `]}`)
			got, err := svc.NormalizeClientNotifications(notificationWSContext(actor), body)
			require.NoError(t, err)
			before, after := notificationWSContext(actor), notificationWSContext(actor)
			before.Request.Header.Set("session_id", sessionID)
			after.Request.Header.Set("session_id", sessionID)
			require.Equal(t, gatewayhttp.GenerateOpenAISessionHashWithFallback(before, body, "user-key-seed"), gatewayhttp.GenerateOpenAISessionHashWithFallback(after, got, "user-key-seed"))
		}
	}
}

// TestClientNotifications_ConstructorOwnsRollout confirms that caller mutation
// after construction cannot silently move a startup rollout to another actor.
func TestClientNotifications_ConstructorOwnsRollout(t *testing.T) {
	ids := []int64{1751}
	svc := NewOpenAIWebSocketExecutor(OpenAIWSDependencies{CodexClientNotificationUserIDs: ids})
	ids[0] = 8
	require.Equal(t, []int64{1751}, svc.CodexClientNotificationUserIDs)
}
