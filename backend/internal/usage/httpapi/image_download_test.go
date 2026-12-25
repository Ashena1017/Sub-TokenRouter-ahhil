package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/usage"
	"github.com/TokenFlux/TokenRouter/internal/usage/httpapi/dto"
	"github.com/TokenFlux/TokenRouter/internal/usage/provider"
)

// imageUsageRepo returns the same rows for team reports and individual lookups.
type imageUsageRepo struct {
	userUsageRepoCapture
}

// GetByID returns one fixture row or the repository's missing-row error.
func (repo *imageUsageRepo) GetByID(_ context.Context, id int64) (*usage.UsageLog, error) {
	for index := range repo.listRows {
		if repo.listRows[index].ID == id {
			return &repo.listRows[index], nil
		}
	}
	return nil, usage.ErrUsageLogNotFound
}

// TestDownloadImageActorScope verifies the list and detail deadlines, partial
// downloads, and ownership checks with temporary files. The payer also owns
// the team and can see a member's row but cannot fetch that member's output.
func TestDownloadImageActorScope(t *testing.T) {
	repo := &imageUsageRepo{}
	repo.listRows = []usage.UsageLog{
		{ID: 10, UserID: 7, RequestID: "local", ImageCount: 2},
		{ID: 11, UserID: 8, BillingUserID: 7, RequestID: "member", ImageCount: 1},
		{ID: 12, UserID: 7, RequestID: "text"},
		{ID: 13, UserID: 7, RequestID: "missing", ImageCount: 1},
	}
	store, err := provider.NewLocalImageStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	data := []byte("\x89PNG\r\n\x1a\nfixture")
	require.NoError(t, store.SaveImage(7, "local", 2, data))
	require.NoError(t, store.SaveImage(8, "member", 1, data))
	require.NoError(t, store.SaveImage(7, "text", 1, data))
	handler := NewUsageHandler(usage.NewUsageService(repo), nil, nil, nil, timezone.NewCalendar(time.UTC))
	handler.SetImageReader(store)
	router := gin.New()
	actor := int64(7)
	group := router.Group("/api/v1", func(c *gin.Context) {
		if actor > 0 {
			c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: actor})
		}
	})
	RegisterUserRoutes(group, handler, func(c *gin.Context) { c.Next() })
	get := func(path, byteRange string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/usage"+path, nil)
		if byteRange != "" {
			request.Header.Set("Range", byteRange)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	var list struct {
		Data struct{ Items []dto.UsageLog }
	}
	listed := get("", "")
	require.Equal(t, http.StatusOK, listed.Code)
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &list))
	require.Len(t, list.Data.Items, 4)
	require.Len(t, list.Data.Items[0].ImageDownloads, 1)
	require.True(t, list.Data.Items[0].ImageDownloads[2].After(time.Now()))
	for _, item := range list.Data.Items[1:] {
		require.Empty(t, item.ImageDownloads)
	}
	require.Contains(t, get("/10", "").Body.String(), `"image_downloads":{"2":`)
	response := get("/10/images/2?request_id=member&user_id=8", "")
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, data, response.Body.Bytes())
	require.Equal(t, "image/png", response.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="image-10-2.png"`, response.Header().Get("Content-Disposition"))
	require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", response.Header().Get("X-Content-Type-Options"))
	partial := get("/10/images/2", "bytes=3-6")
	require.Equal(t, http.StatusPartialContent, partial.Code)
	require.Equal(t, data[3:7], partial.Body.Bytes())
	for _, path := range []string{"/10/images/1", "/10/images/3", "/12/images/1", "/13/images/1", "/99/images/1"} {
		require.Equal(t, http.StatusNotFound, get(path, "").Code, path)
	}
	require.Equal(t, http.StatusBadRequest, get("/10/images/0", "").Code)
	require.Equal(t, http.StatusForbidden, get("/11/images/1", "").Code)
	actor = 8
	require.Equal(t, http.StatusForbidden, get("/10/images/2", "bytes=0-3").Code)
	require.Equal(t, http.StatusOK, get("/11/images/1", "").Code)
	actor = 0
	require.Equal(t, http.StatusUnauthorized, get("/10/images/2", "").Code)
}
