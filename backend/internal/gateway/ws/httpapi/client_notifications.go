package httpapi

import (
	"slices"
	"strings"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
)

// client_notifications.go applies Codex notification compatibility to admitted
// WebSocket request frames. The authenticated API-key actor selects the site
// switch or rollout list. Notification names remain format markers, and the
// shared converter labels their content as client-submitted event data.
//
// First-frame admission, pooled normalization, HTTP bridging, and dedicated
// sessions use this operation before interpreting notification items as tool
// results. A legacy message-size setting does not restrict the converted
// request. Unrelated frame types retain their original representation.

// NormalizeClientNotifications converts supported notification records for
// authenticated API-key actors selected by startup configuration. The private
// principal supplies rollout identity, independent of billing or client headers.
func (s *OpenAIWebSocketExecutor) NormalizeClientNotifications(c *gin.Context, body []byte) ([]byte, error) {
	if s == nil || c == nil || (!s.CodexClientNotifications && len(s.CodexClientNotificationUserIDs) == 0) {
		return body, nil
	}
	actor, authenticated := authctx.GetPrincipal(c)
	if !authenticated || actor.CredentialKind != "api_key" || actor.UserID <= 0 ||
		(!s.CodexClientNotifications && !slices.Contains(s.CodexClientNotificationUserIDs, actor.UserID)) {
		return body, nil
	}
	frameType := strings.TrimSpace(gjson.GetBytes(body, "type").String())
	if frameType != "" && frameType != "response.create" {
		return body, nil
	}

	updated, _, err := requeststate.NormalizeCodexClientNotifications(body, 0)
	if err != nil {
		return nil, gatewayhttp.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket notification payload", err)
	}
	return updated, nil
}
