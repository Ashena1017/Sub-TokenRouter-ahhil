package httpx

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/klauspost/compress/zstd"
)

// body.go reads and decompresses request bodies and binds strictly validated
// JSON input.
// Compressed request headers describe transmitted bytes, while JSON consumers
// need decoded bytes. Successful decoding clears Content-Encoding and the
// transmitted Content-Length header, then records the returned byte count on
// the request. The original body is consumed but stays installed, so owners
// that need replay replace that reader with their returned data.
//
// Decoding streams directly from the request without imposing a second
// byte ceiling after decompression. Allocation hints limit only the initial
// buffer. A caller-supplied transport reader can still return a read error.
// Strict binding separately decodes one JSON value, rejects unknown struct
// fields, requires the trailing stream to end, and invokes Gin validation while
// leaving dynamic map-key validation to its handlers.

const (
	// These capacities bound the initial buffer chosen from ContentLength.
	// Actual copied bytes may grow the buffer, so neither value is a body-size limit.
	requestBodyReadInitCap    = 512
	requestBodyReadMaxInitCap = 1 << 20
)

// bodyScratch retains at most eight MiB of transfer buffers across completed
// body reads; each active reader owns one buffer until its copy loop returns.
var bodyScratch = make(chan []byte, 128)

// ReadRequestBodyWithPrealloc returns consumed body bytes, decoding supported encodings.
// Nil requests or bodies return nil without error. Empty and identity encodings
// return raw bytes; zstd, gzip, x-gzip, and zlib-wrapped deflate are decoded.
// Owners supply any raw-body limit, close the original body, and reinstall a
// reader if another consumer needs to read the returned data.
//
// After successful decoding, encoding and length headers are removed and
// ContentLength describes the returned decoded bytes.
// Read or decode failure leaves those metadata fields as supplied, although the
// original body may already have been consumed.
func ReadRequestBodyWithPrealloc(req *http.Request) ([]byte, error) {
	body, _, err := ReadRequestBodyWithMaxPrealloc(req, requestBodyReadMaxInitCap)
	return body, err
}

// ReadRequestBodyWithMaxPrealloc reads and decompresses the request body using
// maxInitCap as the upper bound on ContentLength-guided buffer preallocation,
// reporting whether transport decompression ran. Nonpositive maxInitCap values
// fall back to the one-MiB public default.
//
// Authenticated gateway routes pass a larger bounded hint for multi-megabyte
// JSON uploads while public routes keep the conservative default. Header
// cleanup and decoder errors match ReadRequestBodyWithPrealloc.
func ReadRequestBodyWithMaxPrealloc(req *http.Request, maxInitCap int) ([]byte, bool, error) {
	if req == nil || req.Body == nil {
		return nil, false, nil
	}
	if maxInitCap <= 0 {
		maxInitCap = requestBodyReadMaxInitCap
	}
	if maxInitCap < requestBodyReadInitCap {
		maxInitCap = requestBodyReadInitCap
	}

	// Treat ContentLength as an allocation hint within caller-supplied initial bounds.
	// Large declared lengths grow storage only as the read loop consumes bytes.
	capHint := requestBodyReadInitCap
	if req.ContentLength > 0 {
		switch {
		case req.ContentLength < int64(requestBodyReadInitCap):
			capHint = requestBodyReadInitCap
		case req.ContentLength > int64(maxInitCap):
			capHint = maxInitCap
		default:
			capHint = int(req.ContentLength)
		}
	}

	enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
	if enc == "" || enc == "identity" {
		body, err := readBody(req.Body, capHint)
		return body, false, err
	}

	// Consume compressed input directly so large uploads do not retain both a
	// complete compressed body and its decoded representation during validation.
	decoded, err := decompressRequestBodyReader(enc, req.Body)
	if err != nil {
		return nil, true, fmt.Errorf("decode Content-Encoding %q: %w", enc, err)
	}

	// Metadata now describes returned decoded bytes. Clear the transmitted
	// encoding and length so a replay owner does not decompress or size them again.
	req.Header.Del("Content-Encoding")
	req.Header.Del("Content-Length")
	req.ContentLength = int64(len(decoded))

	return decoded, true, nil
}

// decompressRequestBodyReader consumes supported compression formats directly
// from source and owns decoder cleanup. Decoder errors propagate before
// request metadata is updated by the caller.
func decompressRequestBodyReader(encoding string, source io.Reader) ([]byte, error) {
	var decoded io.Reader
	switch encoding {
	case "zstd":
		dec, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		decoded = dec
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(source)
		if err != nil {
			return nil, err
		}
		// Closing the decoder releases its state; the HTTP server retains ownership
		// of source, and the completed read determines checksum and body validity.
		defer func() { _ = gr.Close() }()
		decoded = gr
	case "deflate":
		zr, err := zlib.NewReader(source)
		if err != nil {
			return nil, err
		}
		defer func() { _ = zr.Close() }()
		decoded = zr
	default:
		return nil, errors.New("unsupported Content-Encoding")
	}
	return readBody(decoded, requestBodyReadInitCap)
}

// readBody copies the stream in chunks until EOF without retaining partial
// results on error. The scratch pool is independent of the returned buffer.
func readBody(source io.Reader, capacity int) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, capacity))
	var scratch []byte
	select {
	case scratch = <-bodyScratch:
	default:
		scratch = make([]byte, 64<<10)
	}
	// Retain a bounded number of scratch buffers between requests. Overflow
	// buffers become collectible instead of growing a pool with peak concurrency.
	defer func() {
		select {
		case bodyScratch <- scratch:
		default:
		}
	}()
	for {
		n, err := source.Read(scratch)
		if n > 0 {
			_, _ = buf.Write(scratch[:n])
		}
		if err == io.EOF {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// BindJSONStrict decodes one JSON value and applies Gin validation to its target.
// Supply a populated request body and a writable target accepted by encoding/json.
// Unknown struct fields and trailing input are rejected; the target determines
// the value's shape, while handlers validate dynamic maps such as credentials.
func BindJSONStrict(c *gin.Context, target any) error {
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	// A second decode must reach EOF, so another value or malformed suffix
	// cannot be silently accepted after the target's first successful JSON decode.
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("request must contain one JSON object")
	}
	return binding.Validator.ValidateStruct(target)
}
