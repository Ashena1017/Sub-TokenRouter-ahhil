package site

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image"
	"net/url"
	"strings"
	"sync"

	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/draw"
)

// logo.go converts supported inline logos into stable public asset references.
// The database retains the data URL, while public settings and editable responses
// carry a hash-addressed URL. Public display requests can select a smaller WebP
// variant of a static raster image. Editing uses the full-size representation.

// The source path identifies the stored logo. The thumbnail version identifies
// the scaling and encoding policy for immutable public display URLs.
const (
	logoURLPrefix        = "/api/v1/settings/logo/"
	LogoThumbnailVersion = "192-v1"
	logoThumbnailSize    = 192
)

// LogoThumbnailCache retains the last requested display image under its source
// reference. A handler owns one cache, including negative results for unsuitable
// inputs. Callers treat the returned bytes as immutable.
type LogoThumbnailCache struct {
	mu        sync.Mutex
	reference string
	thumbnail []byte
}

// DisplayLogoURL selects the versioned thumbnail for local PNG and JPEG logos.
// The unqualified source reference remains available to settings editors and clients
// that need the original bytes.
func DisplayLogoURL(value string) string {
	reference, _, media := ResolveLogo(value)
	if media == "image/png" || media == "image/jpeg" {
		return reference + "?thumbnail=" + LogoThumbnailVersion
	}
	return reference
}

// LogoURL returns a SHA-256-addressed public URL for a supported inline image. External
// URLs and unsupported data URLs pass through unchanged; identical encoded strings share
// a reference.
func LogoURL(value string) string {
	reference, _, _ := ResolveLogo(value)
	return reference
}

// ResolveLogo computes the source reference and returns the same decoded bytes
// used to validate it. External URLs and unsupported values have no local bytes
// or media type and cannot be served as versioned assets.
func ResolveLogo(value string) (string, []byte, string) {
	data, media, ok := DecodeLogo(value)
	if !ok {
		return value, nil, ""
	}
	hash := sha256.Sum256([]byte(value))
	return logoURLPrefix + hex.EncodeToString(hash[:]), data, media
}

// IsLogoReference recognizes a syntactically valid content-versioned logo reference.
// Settings writers use it to preserve the stored image; the public endpoint separately
// verifies that the reference matches the current image.
func IsLogoReference(value string) bool {
	if !strings.HasPrefix(value, logoURLPrefix) {
		return false
	}
	value = strings.TrimSuffix(value, "?thumbnail="+LogoThumbnailVersion)
	hash, err := hex.DecodeString(strings.TrimPrefix(value, logoURLPrefix))
	return err == nil && len(hash) == sha256.Size
}

// DecodeLogo decodes supported image data URLs into independent bytes and their media
// type. Invalid encodings, unsupported types, empty payloads, or images exceeding eight
// MiB return false. The encoded input is capped before allocation; validation checks
// representation and size rather than parsing image contents.
func DecodeLogo(value string) ([]byte, string, bool) {
	// Bound encoded input before decoding to limit allocation from malformed settings;
	// the separate decoded limit also covers percent-encoded and unencoded image data.
	if !strings.HasPrefix(value, "data:") || len(value) > 12<<20 {
		return nil, "", false
	}
	header, encoded, ok := strings.Cut(strings.TrimPrefix(value, "data:"), ",")
	if !ok {
		return nil, "", false
	}
	media, _, _ := strings.Cut(header, ";")
	switch media {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/svg+xml", "image/x-icon", "image/vnd.microsoft.icon":
	default:
		return nil, "", false
	}
	var data []byte
	var err error
	if strings.HasSuffix(header, ";base64") {
		data, err = base64.StdEncoding.DecodeString(encoded)
	} else {
		var decoded string
		decoded, err = url.PathUnescape(encoded)
		data = []byte(decoded)
	}
	if err != nil || len(data) == 0 || len(data) > 8<<20 {
		return nil, "", false
	}
	return data, media, true
}

// Display selects the smallest available representation for a validated logo.
// Each handler serializes cold conversions and stores at most one thumbnail. When
// conversion cannot reduce the source, the empty entry tells subsequent requests
// to return their original data and media type.
func (cache *LogoThumbnailCache) Display(reference string, data []byte, media string) ([]byte, string) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.reference != reference {
		cache.thumbnail = logoThumbnail(data, media)
		cache.reference = reference
	}
	if cache.thumbnail == nil {
		return data, media
	}
	return cache.thumbnail, "image/webp"
}

// logoThumbnail scales static PNG and JPEG logos to fit a high-density 64px icon.
// Reject oversized decodes before allocating pixel buffers. Animated PNG and EXIF
// images retain their source representation because conversion drops frame and
// orientation metadata. A nil result selects the original asset.
func logoThumbnail(data []byte, media string) []byte {
	if media != "image/png" && media != "image/jpeg" {
		return nil
	}
	if bytes.Contains(data, []byte("acTL")) || bytes.Contains(data, []byte("Exif\x00\x00")) || bytes.Contains(data, []byte("eXIf")) {
		return nil
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != media || config.Width < 1 || config.Height < 1 {
		return nil
	}
	longest := max(config.Width, config.Height)
	if longest <= logoThumbnailSize || longest > ShareImageMaxDimension {
		return nil
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	width := max(1, (config.Width*logoThumbnailSize+longest/2)/longest)
	height := max(1, (config.Height*logoThumbnailSize+longest/2)/longest)
	thumb := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(thumb, thumb.Bounds(), source, source.Bounds(), draw.Src, nil)
	var encoded bytes.Buffer
	if err := nativewebp.Encode(&encoded, thumb, nil); err != nil || encoded.Len() >= len(data) {
		return nil
	}
	return encoded.Bytes()
}
