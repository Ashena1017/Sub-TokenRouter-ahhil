package httpapi

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// image_retention.go binds completed image files to the actor and local
// request identifier that usage recording will persist. The gateway runs the
// observer before downstream delivery so a failed write still leaves a copy
// for the caller. Requests without an authenticated principal skip storage.
//
// Native image responses can contain inline data or a provider URL. The
// observer uses a separate decoder to keep its byte counts out of settlement
// and the provider's protected downloader for URL-only results. Failures leave
// delivery intact and diagnostics omit image data and signed URLs.

// UsageImageWriter copies one validated output before returning to the response reader.
type UsageImageWriter func(userID int64, requestID string, index int, data []byte) error

// forRequest captures the authenticated actor independently of the paying account.
// The returned callback borrows each output for the duration of the write.
func (write UsageImageWriter) forRequest(c *gin.Context) func(int, []byte) {
	if write == nil || c == nil || c.Request == nil {
		return nil
	}
	actor, ok := authctx.GetPrincipal(c)
	requestID := telemetry.RequestIDValue(c.Request.Context())
	if !ok || actor.UserID <= 0 || requestID == "" {
		return nil
	}
	return func(index int, data []byte) {
		if len(data) == 0 || write(actor.UserID, requestID, index, data) != nil {
			logging.LegacyPrintf("gateway.images", "image retention failed request_id=%s index=%d", requestID, index)
		}
	}
}

// imageObserver validates inline and downloaded bytes independently of delivery.
// A failed optional URL backfill already attempted the download, so the observer
// skips a second fetch for that item.
func (output *OpenAIResponseOutput) imageObserver(ctx context.Context, c *gin.Context, download openai.ImageBackfillOptions) func(int, images.Item) {
	save := output.SaveImage.forRequest(c)
	if save == nil {
		return nil
	}
	decoder := upstream.NewImageResponse(output.Options.ImageLimits)
	backfilled := download.Enabled && !download.Stream && !strings.EqualFold(strings.TrimSpace(download.ResponseFormat), "url")
	return func(index int, item images.Item) {
		var file images.Output
		var err error
		switch {
		case item.Decoded != nil:
			file = *item.Decoded
		case len(item.InlineData()) > 0:
			file, err = decoder.DecodeOutput(item.InlineData())
		case len(item.URL) > 0 && !backfilled && download.ValidateURL != nil:
			var data []byte
			data, err = download.FetchBytes(ctx, string(item.URL))
			if err == nil {
				file, err = decoder.ValidateOutput(data)
			}
		}
		if err != nil {
			save(index, nil)
			return
		}
		save(index, file.Bytes)
	}
}
