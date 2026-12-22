package requestcapture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

type receiver struct {
	path    string
	headers http.Header
	host    string
	body    []byte
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

// TestClientRespectsCaptureScope attaches an archive to a generation request.
// The output download borrows its context but skips recording, and a missing
// client or transport never causes capture to select one on the caller's behalf.
func TestClientRespectsCaptureScope(t *testing.T) {
	ctx := context.WithValue(t.Context(), telemetry.RequestID, telemetry.NewRequestID())
	inbound, finish := NewArchive(t.TempDir()).Begin(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil), nil)
	require.NotNil(t, finish)
	defer finish(0, http.StatusOK)
	ctx = inbound.Context()
	require.Nil(t, Client(ctx, nil, 0))
	client := &http.Client{}
	require.Same(t, client, Client(ctx, client, 0))
	client.Transport = &http.Transport{}
	download := telemetry.WithoutRequestCapture(ctx)
	require.Nil(t, FromContext(download))
	require.Same(t, client, Client(download, client, 0))
	require.NotSame(t, client, Client(ctx, client, 0))
}

func TestTransportRewindAndDialFailure(t *testing.T) {
	root := t.TempDir()
	ctx := context.WithValue(t.Context(), telemetry.RequestID, telemetry.NewRequestID())
	in, finish := NewArchive(root).Begin(httptest.NewRequestWithContext(ctx, "GET", "/", nil), nil)
	require.NotNil(t, finish)
	defer finish(0, 200)
	ctx = in.Context()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://peer.invalid/", strings.NewReader("retried upload"))
	require.NoError(t, err)
	failure := errors.New("network failed")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		trace := httptrace.ContextClientTrace(r.Context())
		trace.GotConn(httptrace.GotConnInfo{})
		buf := make([]byte, 3)
		_, err := io.ReadFull(r.Body, buf)
		require.NoError(t, err)
		trace.WroteRequest(httptrace.WroteRequestInfo{Err: failure})
		again, err := r.GetBody()
		require.NoError(t, err)
		trace.GotConn(httptrace.GotConnInfo{})
		require.NoError(t, r.Body.Close())
		_, err = io.Copy(io.Discard, again)
		require.NoError(t, err)
		require.NoError(t, again.Close())
		trace.WroteRequest(httptrace.WroteRequestInfo{})
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	resp, err := Client(ctx, client, 87).Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	read := archiveReader(t, root, FromContext(ctx).dir)
	var first, second, failed message
	require.NoError(t, json.Unmarshal(read("000001-upstream.json.age"), &first))
	require.NoError(t, json.Unmarshal(read("000002-upstream.json.age"), &second))
	require.Equal(t, "retried", first.Outcome)
	require.False(t, first.Body.Complete)
	require.Equal(t, "ret", string(read(first.Body.File)))
	require.True(t, second.Body.Complete)
	require.Equal(t, "retried upload", string(read(second.Body.File)))
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { _ = r.Body.Close(); return nil, failure })
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, "https://peer.invalid/", strings.NewReader("unsent"))
	require.NoError(t, err)
	_, err = Client(ctx, client, 87).Do(req)
	require.ErrorIs(t, err, failure)
	require.NoError(t, json.Unmarshal(read("000003-upstream.json.age"), &failed))
	require.Equal(t, "transport_error", failed.Outcome)
	require.False(t, failed.HeadersWritten)
	require.False(t, failed.Body.Complete)
	require.Empty(t, failed.Body.File)
}

func TestTransportMatchesReceiverAcrossRedirect(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		name := "HTTP1"
		if h2 {
			name = "HTTP2"
		}
		t.Run(name, func(t *testing.T) {
			seen := make(chan receiver, 2)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				seen <- receiver{r.URL.Path, r.Header.Clone(), r.Host, data}
				w.Header().Set("X-Peer-ID", "peer"+r.URL.Path)
				if r.URL.Path == "/first" {
					w.Header().Set("Location", "/second")
					w.WriteHeader(307)
					return
				}
				w.WriteHeader(200)
			}))
			server.EnableHTTP2 = h2
			if h2 {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			var upload bytes.Buffer
			form := multipart.NewWriter(&upload)
			file, err := form.CreateFormFile("image", "image.bin")
			require.NoError(t, err)
			_, err = file.Write(bytes.Repeat([]byte{0xff, 0, 0x83, 1}, 32769))
			require.NoError(t, err)
			require.NoError(t, form.Close())
			dir := filepath.Join(t.TempDir(), "capture")
			archive := NewArchive(dir)
			id := telemetry.NewRequestID()
			ctx := context.WithValue(t.Context(), telemetry.RequestID, id)
			in := httptest.NewRequestWithContext(ctx, "POST", "/v1/images/edits?key=secret-in-query&size=4k", bytes.NewReader(upload.Bytes()))
			in.Header.Set("Content-Type", form.FormDataContentType())
			in.Header.Set("X-Api-Key", "secret-client-key")
			in.Header["X-Client-Feature"] = []string{"one", "two"}
			in, finish := archive.Begin(in, nil)
			require.NotNil(t, finish)
			input, err := io.ReadAll(in.Body)
			require.NoError(t, err)
			require.Equal(t, upload.Bytes(), input)
			finish(23, 200)
			ctx = telemetry.BeginRequestAttempt(telemetry.WithRequestProvider(in.Context(), 44, "X-Peer-ID"), 2)
			outbound := []byte("{\"model\":\"changed\",\"stream\":true}\n")
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/first", bytes.NewReader(outbound))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer secret-provider-key")
			req.Header["X-Multi"] = []string{"first", "second"}
			original := server.Client().Transport
			resp, err := Client(ctx, server.Client(), 44).Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Same(t, original, server.Client().Transport)
			s := FromContext(in.Context())
			read := archiveReader(t, dir, s.dir)
			var entry message
			require.NoError(t, json.Unmarshal(read("ingress.json.age"), &entry))
			require.True(t, entry.Body.Complete)
			require.Equal(t, int64(23), entry.APIKeyID)
			require.Equal(t, upload.Bytes(), read(entry.Body.File))
			require.Equal(t, []string{"one", "two"}, entry.Headers.Values("X-Client-Feature"))
			require.Equal(t, "[credential]", entry.Headers.Get("X-Api-Key"))
			require.NotContains(t, entry.URL, "secret-in-query")
			require.Contains(t, entry.URL, "size=4k")
			for _, filename := range []string{"000001-upstream.json.age", "000002-upstream.json.age"} {
				actual := <-seen
				var record message
				require.NoError(t, json.Unmarshal(read(filename), &record))
				require.Equal(t, actual.path, record.Target)
				require.Equal(t, id, record.RequestID)
				require.Equal(t, 2, record.Attempt)
				require.Equal(t, int64(44), record.ProviderID)
				require.Equal(t, "peer"+actual.path, record.UpstreamID)
				require.True(t, record.HeadersWritten)
				require.Equal(t, "written", record.WriteState)
				require.True(t, record.Body.Complete)
				require.Equal(t, actual.body, read(record.Body.File))
				require.Equal(t, outbound, actual.body)
				fields := make(http.Header)
				for key, values := range record.WrittenHeaders {
					for _, v := range values {
						fields.Add(key, v)
					}
				}
				for key, values := range actual.headers {
					if key == "Authorization" {
						require.Equal(t, "[credential]", fields.Get(key))
						continue
					}
					require.Equal(t, values, fields.Values(key), key)
				}
				require.NotEmpty(t, fields.Get("User-Agent"))
				require.Equal(t, "gzip", fields.Get("Accept-Encoding"))
				if h2 {
					require.Equal(t, actual.host, fields.Get(":authority"))
					require.Equal(t, actual.path, fields.Get(":path"))
				} else {
					require.Equal(t, actual.host, fields.Get("Host"))
				}
			}
		})
	}
}

func archiveReader(t *testing.T, root, dir string) func(string) []byte {
	t.Helper()
	key, err := os.ReadFile(filepath.Join(root, "identity.txt"))
	require.NoError(t, err)
	identity, err := age.ParseHybridIdentity(strings.TrimSpace(string(key)))
	require.NoError(t, err)
	return func(name string) []byte {
		t.Helper()
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret-")
		clear, err := age.Decrypt(bytes.NewReader(data), identity)
		require.NoError(t, err)
		body, err := io.ReadAll(clear)
		require.NoError(t, err)
		return body
	}
}
