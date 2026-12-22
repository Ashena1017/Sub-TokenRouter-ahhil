package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// body.go reads request bodies, adapts lenient JSON normalization errors for
// HTTP handlers, and rejects JSON objects containing duplicate or ambiguous
// protocol field names. Client JSON can contain raw control bytes that a strict
// parser rejects inside strings. Gateway adapters delegate that compatibility
// pass to the OpenAI normalizer, record decoded payload telemetry, and
// translate its expanded-size limit into the HTTP error type consumed by
// endpoint handlers.
//
// Both shared readers reject syntactically valid JSON objects that carry
// duplicate member names or non-canonical protocol field casing before a
// handler inspects individual fields. Malformed JSON and non-JSON payloads such
// as multipart uploads pass through unchanged so each endpoint preserves its
// own parse-error ordering and multipart handling.

// gatewayRequestBodyMaxInitCap bounds initial buffer preallocation for
// authenticated gateway JSON uploads. Larger uploads grow the buffer as bytes
// arrive so an untrusted Content-Length cannot force a large initial allocation.
const gatewayRequestBodyMaxInitCap = 8 << 20

// utf8ByteOrderMark is the optional leading U+FEFF byte sequence removed by
// lenient JSON readers before inspecting object members.
var utf8ByteOrderMark = []byte{0xEF, 0xBB, 0xBF}

// restoredRequestBody wraps an immutable in-memory request body slice as an
// io.ReadCloser so repeated gateway admission and handler reads can reuse the
// slice at offset zero without copying while ordinary io.Reader callers advance
// reader normally.
type restoredRequestBody struct {
	data   []byte        // immutable restored request body bytes
	reader *bytes.Reader // byte stream cursor for io.Reader consumers
}

// Read advances reader across the restored request body slice.
func (b *restoredRequestBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

// WriteTo streams remaining restored request body bytes to w without copying.
func (b *restoredRequestBody) WriteTo(w io.Writer) (int64, error) {
	return b.reader.WriteTo(w)
}

// Close satisfies io.ReadCloser without releasing caller-owned byte storage.
func (*restoredRequestBody) Close() error {
	return nil
}

// readGatewayRequestBodyWithMaxPrealloc returns an unread restored in-memory
// body slice directly when no Content-Encoding remains to decode, or delegates
// to httpx.ReadRequestBodyWithMaxPrealloc otherwise.
func readGatewayRequestBodyWithMaxPrealloc(req *http.Request, maxInitCap int) ([]byte, bool, error) {
	if req != nil {
		enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
		if enc == "" || enc == "identity" {
			if rb, ok := req.Body.(*restoredRequestBody); ok && rb.reader.Len() == len(rb.data) {
				// Advance the restored reader to EOF so downstream callers observe
				// the same consumed-body postcondition and non-nil empty slice as io.Copy.
				_, _ = rb.reader.Seek(0, io.SeekEnd)
				if len(rb.data) == 0 {
					return []byte{}, false, nil
				}
				return rb.data, false, nil
			}
		}
	}
	if req == nil {
		return nil, false, nil
	}
	return httpx.ReadRequestBodyWithBudget(req, maxInitCap, func(size int64) error {
		return reserveRequestBody(req.Context(), size)
	})
}

// ReadLenientJSONRequestBodyWithPrealloc reads and decodes the body before
// escaping raw control bytes inside JSON strings. maxNormalizedBytes limits the
// normalized result. Cancellation after upload skips normalization; successful
// reads record decoded payload bytes and elapsed decode time.
func ReadLenientJSONRequestBodyWithPrealloc(req *http.Request, maxNormalizedBytes int64) ([]byte, error) {
	if req == nil {
		return nil, nil
	}
	startedAt := time.Now()
	maxInitCap := gatewayRequestBodyMaxInitCap
	if maxNormalizedBytes > 0 && maxNormalizedBytes < int64(maxInitCap) {
		maxInitCap = int(maxNormalizedBytes)
	}
	body, compressed, err := readGatewayRequestBodyWithMaxPrealloc(req, maxInitCap)
	if err != nil {
		return nil, err
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	normalized, err := NormalizeLenientJSONRequestBody(body, maxNormalizedBytes)
	if err != nil {
		return nil, err
	}
	if err := reserveRequestBody(req.Context(), int64(len(normalized))); err != nil {
		return nil, err
	}
	if err := rejectAmbiguousJSONObject(req.Context(), normalized); err != nil {
		return nil, err
	}
	if req != nil {
		timing.ObserveBodyDecode(req.Context(), int64(len(normalized)), compressed, time.Since(startedAt))
	}
	return normalized, nil
}

// NormalizeLenientJSONRequestBody normalizes client JSON and translates size failures
// to http.MaxBytesError with the same limit. A nonpositive limit selects the
// protocol normalizer's 64 MiB default. Output may share body storage, and malformed
// JSON structure remains for the caller's validator to reject.
func NormalizeLenientJSONRequestBody(body []byte, limit int64) ([]byte, error) {
	result, err := openai.NormalizeLenientJSONRequestBody(body, limit)
	// HTTP handlers recognize MaxBytesError to choose their body-too-large response.
	// Keep the protocol normalizer's limit so expansion failures report the same configured bound.
	if exceeded, ok := errors.AsType[*openai.BodyLimitError](err); ok {
		return nil, &http.MaxBytesError{Limit: exceeded.Limit}
	}
	return result, err
}

// ReadRequestBodyWithPrealloc delegates body reading and decompression to httpx
// with its bounded initial allocation and records decoded payload
// telemetry. A nil request or body returns nil without error. The reader consumes
// the body; successful decoding updates encoding and length metadata, while callers
// that need to reread input install a replacement body themselves.
//
// Cancellation after upload skips field validation. The compression reader
// rejects decoded bytes exceeding 64 MiB. Decoded JSON
// objects with duplicate or case-ambiguous fields fail with
// wirejson.RequestFieldError, while multipart and non-JSON payloads pass
// through unchanged for the endpoint's own parser.
func ReadRequestBodyWithPrealloc(req *http.Request) ([]byte, error) {
	if req == nil {
		return nil, nil
	}
	startedAt := time.Now()
	body, compressed, err := readGatewayRequestBodyWithMaxPrealloc(req, gatewayRequestBodyMaxInitCap)
	if err != nil {
		return nil, err
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if err := rejectAmbiguousJSONObject(req.Context(), body); err != nil {
		return nil, err
	}
	if req != nil {
		timing.ObserveBodyDecode(req.Context(), int64(len(body)), compressed, time.Since(startedAt))
	}
	return body, nil
}

// RequestBodyReadErrorMessage returns a bounded field-specific message when err
// reports a duplicate or ambiguous JSON key, and the generic read-failure text
// for transport or decompression failures.
func RequestBodyReadErrorMessage(err error) string {
	if fieldErr, ok := errors.AsType[*wirejson.RequestFieldError](err); ok {
		return fieldErr.Error()
	}
	return "Failed to read request body"
}

// RequestBodyParseErrorMessage returns a bounded field-specific message when
// err reports a duplicate or ambiguous JSON key, and the generic parse-failure
// text for malformed or non-object JSON inputs.
func RequestBodyParseErrorMessage(err error) string {
	if fieldErr, ok := errors.AsType[*wirejson.RequestFieldError](err); ok {
		return fieldErr.Error()
	}
	return "Failed to parse request body"
}

// ensureRequestValidationMemo attaches a per-request BodyValidationMemo to
// c.Request's context when absent so shared readers, handlers, and gateway
// parsers reuse strict object validation on identical immutable slices.
func ensureRequestValidationMemo(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	ctx := c.Request.Context()
	withMemo := requeststate.WithBodyValidationMemo(ctx)
	if withMemo != ctx {
		c.Request = c.Request.WithContext(withMemo)
	}
}

// rejectAmbiguousJSONObject returns wirejson.RequestFieldError when body is a
// syntactically valid JSON object with colliding or non-canonical protocol
// member names, and nil for malformed JSON or non-object payloads while caching
// the underlying validation result on ctx for the exact trimmed subslice.
func rejectAmbiguousJSONObject(ctx context.Context, body []byte) error {
	trimmed := bytes.TrimPrefix(body, utf8ByteOrderMark)
	err := requeststate.ValidateRequestObject(ctx, trimmed)
	if fieldErr, ok := errors.AsType[*wirejson.RequestFieldError](err); ok {
		return fieldErr
	}
	return nil
}
