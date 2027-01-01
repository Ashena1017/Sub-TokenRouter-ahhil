package provider

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// binary_test.go verifies artifact selection, required checksums, and extraction
// before handing a candidate to managed switching. The handoff fixture observes
// executable bytes while the current installed path remains unchanged.

// binaryFixtureClient redirects trusted asset metadata to an HTTP fixture
// server.
type binaryFixtureClient struct {
	url string // local fixture server address
	// downloads optionally records requested asset URLs in the caller-owned slice.
	// Its pointer remains shared, and these fixtures use the client sequentially.
	downloads *[]string
}

// DownloadFile records the requested trusted URL when tracking is enabled, then
// reads the fixture server archive endpoint using context. It writes at most
// max bytes to dest; this fixture truncates excess bytes and does not validate
// response status or real asset redirects.
func (c binaryFixtureClient) DownloadFile(ctx context.Context, url, dest string, max int64) error {
	if c.downloads != nil {
		*c.downloads = append(*c.downloads, url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/archive", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	// Close the fixture response after reading its payload. Close errors are
	// discarded so these helpers report request/read/write results observed by the
	// install scenario.
	defer func() { _ = res.Body.Close() }()
	// The fixture caps returned bytes at the installer limit.
	data, err := io.ReadAll(io.LimitReader(res.Body, max))
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600)
}

// FetchChecksumFile reads the fixture server checksum endpoint using context
// and ignores the requested checksum URL. It returns the entire response body,
// leaving size and status unchecked; trusted-host and redirect behavior belongs
// to separate client tests.
func (c binaryFixtureClient) FetchChecksumFile(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/checksum", nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	// Close the fixture response after reading its payload. Close errors are
	// discarded so these helpers report request/read/write results observed by the
	// install scenario.
	defer func() { _ = res.Body.Close() }()
	return io.ReadAll(res.Body)
}

// TestBinaryInstallAndRollback verifies current and legacy artifact selection.
// Checksum and queue failures must retain the serving bytes, while successful
// preparation hands extracted content to the supervisor without replacing it.
func TestBinaryInstallAndRollback(t *testing.T) {
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	// Use a legacy entry inside a current-name archive so selection of the asset
	// and compatibility of its contained executable are exercised independently.
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "sub2api", Mode: 0o755, Size: 3}))
	_, err := tw.Write([]byte("new"))
	require.NoError(t, err)
	// Finish the tar stream before the gzip wrapper so the compressed fixture
	// contains tar termination followed by the gzip trailer.
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	name := "tokenrouter_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	sum := fmt.Sprintf("%x  %s\n", sha256.Sum256(buffer.Bytes()), name)
	// The handler serves fixed archive or checksum fixture data. Both response
	// write errors are ignored; client reads and resulting hash/install assertions
	// determine the scenario outcome.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/checksum" {
			_, _ = io.WriteString(w, sum)
		} else {
			_, _ = w.Write(buffer.Bytes())
		}
	}))
	defer server.Close()
	assets := []ops.Asset{{Name: name, DownloadURL: "https://github.com/fixture/" + name}, {Name: "checksums.txt", DownloadURL: "https://github.com/fixture/checksums.txt"}}
	exe := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
	var downloads []string
	installer := NewBinaryInstaller(binaryFixtureClient{url: server.URL, downloads: &downloads}, func() (string, error) { return exe, nil })
	var candidate []byte
	installer.queue = func(ctx context.Context, path string) error {
		var err error
		candidate, err = os.ReadFile(path)
		return err
	}

	legacyName := "sub2api_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	assets = append(assets, ops.Asset{Name: legacyName, DownloadURL: "https://github.com/fixture/" + legacyName})
	require.NoError(t, installer.Apply(context.Background(), assets))
	require.Equal(t, "https://github.com/fixture/"+name, downloads[0])
	data, err := os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	require.Equal(t, "new", string(candidate))
	installer.queue = func(context.Context, string) error { return errors.New("planned queue failure") }
	require.ErrorContains(t, installer.Apply(context.Background(), assets), "planned queue failure")
	data, err = os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	installer.queue = func(ctx context.Context, path string) error {
		var err error
		candidate, err = os.ReadFile(path)
		return err
	}

	sum = "bad  " + name + "\n"
	require.ErrorContains(t, installer.Apply(context.Background(), assets), "checksum mismatch")
	data, err = os.ReadFile(exe)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	// Remove the current-name asset from this selection and recompute the checksum
	// filename for the historical archive. The trusted request record then
	// identifies the legacy asset used.
	sum = fmt.Sprintf("%x  %s\n", sha256.Sum256(buffer.Bytes()), legacyName)
	require.NoError(t, installer.Apply(context.Background(), assets[1:]))
	require.Equal(t, "https://github.com/fixture/"+legacyName, downloads[len(downloads)-1])
	require.Equal(t, "new", string(candidate))
}

// TestBinaryInstallAssetFilename serves compressed releases through URLs whose
// paths differ from their asset names. Installation must verify and extract the
// named archive, retain the serving executable, and reject missing or mismatched
// checksums before handing the candidate to its supervisor.
func TestBinaryInstallAssetFilename(t *testing.T) {
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "tokenrouter", Mode: 0o755, Size: 3}))
	_, err := tw.Write([]byte("new"))
	require.NoError(t, err)
	// Close the tar writer before gzip so each format writes its trailer before
	// the completed compressed archive is hashed and served to the installer.
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	for _, tt := range []struct {
		name        string // installation scenario name
		prefix      string // release product prefix
		url         string // requested archive URL
		checksum    bool   // checksum asset inclusion
		badChecksum bool   // mismatched digest fixture
	}{
		{name: "asset API with checksum", prefix: "tokenrouter_", url: "https://api.github.com/repos/test/private/releases/assets/123", checksum: true},
		{name: "asset API without checksum", prefix: "tokenrouter_", url: "https://api.github.com/repos/test/private/releases/assets/123"},
		{name: "browser URL with query and fragment", prefix: "tokenrouter_", url: "https://github.com/test/private/releases/download/v1/archive.tar.gz?download=1#asset", checksum: true},
		{name: "legacy asset API", prefix: "sub2api_", url: "https://api.github.com/repos/test/private/releases/assets/123", checksum: true},
		{name: "asset API checksum mismatch", prefix: "tokenrouter_", url: "https://api.github.com/repos/test/private/releases/assets/123", checksum: true, badChecksum: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := tt.prefix + "1.0.0_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
			sum := fmt.Sprintf("%x  %s\n", sha256.Sum256(buffer.Bytes()), name)
			if tt.badChecksum {
				sum = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte("different archive")), name)
			}
			// Fixture responses ignore write errors because client reads and installed
			// bytes expose any incomplete payload before this scenario can succeed.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/checksum" {
					_, _ = io.WriteString(w, sum)
				} else {
					_, _ = w.Write(buffer.Bytes())
				}
			}))
			defer server.Close()
			assets := []ops.Asset{{Name: name, DownloadURL: tt.url}}
			if tt.checksum {
				assets = append(assets, ops.Asset{Name: "checksums.txt", DownloadURL: "https://api.github.com/repos/test/private/releases/assets/456"})
			}
			exe := filepath.Join(t.TempDir(), "server")
			require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
			var downloads []string
			installer := NewBinaryInstaller(binaryFixtureClient{url: server.URL, downloads: &downloads}, func() (string, error) { return exe, nil })
			var candidate []byte
			installer.queue = func(ctx context.Context, path string) error {
				var err error
				candidate, err = os.ReadFile(path)
				return err
			}

			err := installer.Apply(context.Background(), assets)
			if !tt.checksum {
				require.ErrorContains(t, err, "checksums.txt is required")
				require.Empty(t, downloads)
				return
			}
			if tt.badChecksum {
				require.ErrorContains(t, err, "checksum mismatch")
				data, readErr := os.ReadFile(exe)
				require.NoError(t, readErr)
				require.Equal(t, "old", string(data))
				require.NoFileExists(t, exe+".backup")
			} else {
				require.NoError(t, err)
				data, readErr := os.ReadFile(exe)
				require.NoError(t, readErr)
				require.Equal(t, "old", string(data))
				require.Equal(t, "new", string(candidate))
				require.NoFileExists(t, exe+".backup")
			}
			require.Equal(t, []string{tt.url}, downloads)
		})
	}
}

// TestBinaryInstallRejectsAssetPaths supplies platform-matching names containing
// directory separators. Invalid names must fail before downloading or changing
// either the installed executable or its retained backup.
func TestBinaryInstallRejectsAssetPaths(t *testing.T) {
	platform := runtime.GOOS + "_" + runtime.GOARCH
	for _, name := range []string{
		"tokenrouter_../" + platform + ".tar.gz",
		"tokenrouter_..\\" + platform + ".tar.gz",
	} {
		t.Run(name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "server")
			require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
			var downloads []string
			installer := NewBinaryInstaller(binaryFixtureClient{downloads: &downloads}, func() (string, error) { return exe, nil })
			err := installer.Apply(context.Background(), []ops.Asset{{Name: name, DownloadURL: "https://api.github.com/repos/test/private/releases/assets/123"}})
			require.ErrorContains(t, err, "invalid archive name")
			require.Empty(t, downloads)
			data, readErr := os.ReadFile(exe)
			require.NoError(t, readErr)
			require.Equal(t, "old", string(data))
			require.NoFileExists(t, exe+".backup")
		})
	}
}

// TestBinaryArchiveNameCompatibility writes tar entries with either product
// name in both mixed orders and each name alone. It checks extraction chooses
// tokenrouter when present and accepts sub2api as the sole compatible payload.
func TestBinaryArchiveNameCompatibility(t *testing.T) {
	for _, names := range [][]string{{"sub2api"}, {"tokenrouter"}, {"sub2api", "tokenrouter"}, {"tokenrouter", "sub2api"}} {
		var buffer bytes.Buffer
		tw := tar.NewWriter(&buffer)
		for _, name := range names {
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(name))}))
			_, err := tw.Write([]byte(name))
			require.NoError(t, err)
		}
		require.NoError(t, tw.Close())
		dir := t.TempDir()
		archive := filepath.Join(dir, "fixture.tar")
		require.NoError(t, os.WriteFile(archive, buffer.Bytes(), 0o600))
		dest := filepath.Join(dir, "installed")
		installer := NewBinaryInstaller(nil, nil)
		require.NoError(t, installer.extractBinary(archive, dest))
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		want := "tokenrouter"
		if len(names) == 1 {
			want = names[0]
		}
		require.Equal(t, want, string(got))
	}
}
