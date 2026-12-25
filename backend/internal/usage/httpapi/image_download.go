package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
	"github.com/TokenFlux/TokenRouter/internal/usage"
	"github.com/TokenFlux/TokenRouter/internal/usage/httpapi/dto"
	"github.com/TokenFlux/TokenRouter/internal/usage/httpapi/ports"
)

// image_download.go exposes saved image outputs to their generating user.
// Team reports can include other actors, so listing checks ownership before
// looking up deadlines. Downloads load the usage row again and use its local
// request identifier to open the file, including for range requests.

// SetImageReader binds local downloads before the handler starts serving requests.
func (h *UsageHandler) SetImageReader(reader ports.ImageReader) {
	h.images = reader
}

// userUsageDTO adds available downloads to the actor's image records.
func (h *UsageHandler) userUsageDTO(c *gin.Context, record *usage.UsageLog, userID int64) *dto.UsageLog {
	row := dto.FromUsage(record, locale.FromContext(c.Request.Context()))
	if h.images != nil && userID > 0 && record.UserID == userID && record.ImageCount > 0 && record.RequestID != "" {
		row.ImageDownloads = h.images.ImageExpirations(userID, record.RequestID)
		for index := range row.ImageDownloads {
			if index <= 0 || index > record.ImageCount {
				delete(row.ImageDownloads, index)
			}
		}
	}
	return row
}

// DownloadImage streams a saved output from the authenticated actor's usage row.
// Each request rechecks ownership and availability before serving any bytes.
func (h *UsageHandler) DownloadImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	record := h.ownedUsage(c)
	if record == nil {
		return
	}
	index, err := strconv.Atoi(c.Param("index"))
	if err != nil || index <= 0 {
		response.BadRequest(c, "Invalid image index")
		return
	}
	if h.images == nil || record.RequestID == "" || index > record.ImageCount {
		response.NotFound(c, "Image unavailable or expired")
		return
	}
	file, err := h.images.OpenImage(record.UserID, record.RequestID, index)
	if err != nil {
		response.NotFound(c, "Image unavailable or expired")
		return
	}
	defer func() { _ = file.Close() }()
	var header [512]byte
	count, err := io.ReadFull(file, header[:])
	if err != nil && err != io.ErrUnexpectedEOF {
		response.NotFound(c, "Image unavailable or expired")
		return
	}
	contentType := http.DetectContentType(header[:count])
	extension := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp", "image/gif": "gif"}[contentType]
	if _, err := file.Seek(0, io.SeekStart); err != nil || extension == "" {
		response.NotFound(c, "Image unavailable or expired")
		return
	}
	name := fmt.Sprintf("image-%d-%d.%s", record.ID, index, extension)
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(c.Writer, c.Request, name, time.Time{}, file)
}
