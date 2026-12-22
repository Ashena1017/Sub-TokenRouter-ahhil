package requestcapture

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
)

// transport.go attaches observation to the HTTP encoder for each dispatch.
// Redirects and provider-level retries reenter RoundTrip. Transparent retries
// inside Go's transport select another connection and can reopen GetBody. Both
// share the original request context, but each write owns a separate archive.
//
// A dispatch tracks the exchange associated with the connection currently
// writing the request. When the transport opens another connection, the old
// exchange records its partial body and the next write receives a new entry.
// The wrapper borrows the client's configured transport so observing a dispatch
// leaves connection reuse and proxy selection with the caller.

type transport struct {
	base       http.RoundTripper
	providerID int64
}

type dispatch struct {
	mu         sync.Mutex
	req        *http.Request
	session    *Session
	providerID int64
	connected  bool
	entry      *exchange
}

// Client wraps the borrowed client's configured transport for an active archive
// session. It returns the input unchanged if the client, transport or session
// is absent. The copy shares the caller's cookie jar and pooled connections.
func Client(ctx context.Context, client *http.Client, providerID int64) *http.Client {
	if client == nil || client.Transport == nil || FromContext(ctx) == nil {
		return client
	}
	copyClient := *client
	copyClient.Transport = &transport{base: client.Transport, providerID: providerID}
	return &copyClient
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	s := FromContext(req.Context())
	if s == nil {
		return t.base.RoundTrip(req)
	}
	d := &dispatch{req: req, session: s, providerID: t.providerID}
	d.entry = d.start()
	trace := &httptrace.ClientTrace{GotConn: d.gotConn, WroteHeaderField: d.header, WroteHeaders: d.headersWritten, WroteRequest: d.wroteRequest}
	clone := req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	clone.Body = d.observe(req.Body)
	if req.GetBody != nil {
		clone.GetBody = func() (io.ReadCloser, error) {
			body, err := req.GetBody()
			if err != nil {
				return body, err
			}
			return d.observe(body), nil
		}
	}
	resp, err := t.base.RoundTrip(clone)
	entry := d.current()
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if resp != nil {
		entry.message.Status = resp.StatusCode
		entry.message.Protocol = resp.Proto
		entry.message.setTLS(resp.TLS)
		entry.message.UpstreamID = resp.Header.Get(entry.message.UpstreamIDHeader)
	}
	if err != nil {
		entry.message.Outcome = "transport_error"
	} else {
		entry.message.Outcome = "response_received"
	}
	entry.persist()
	return resp, err
}

func (d *dispatch) start() *exchange {
	entry := d.session.newExchange(d.req, d.session.nextName("upstream"))
	if d.providerID > 0 {
		entry.message.ProviderID = d.providerID
	}
	entry.persist()
	return entry
}

func (d *dispatch) current() *exchange {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.entry
}

func (d *dispatch) observe(body io.ReadCloser) io.ReadCloser {
	if body == nil || body == http.NoBody {
		return body
	}
	return &observedBody{ReadCloser: body, bind: d.current, trailers: d.req.Trailer}
}

func (d *dispatch) gotConn(info httptrace.GotConnInfo) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.connected {
		old := d.entry
		old.mu.Lock()
		old.finishBody(false)
		old.message.Outcome = "retried"
		old.persist()
		old.mu.Unlock()
		d.entry = d.start()
	}
	d.connected = true
	if info.Conn != nil {
		d.entry.mu.Lock()
		d.entry.message.Remote = info.Conn.RemoteAddr().String()
		if conn, ok := info.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok {
			state := conn.ConnectionState()
			d.entry.message.setTLS(&state)
		}
		d.entry.mu.Unlock()
	}
}

func (d *dispatch) header(name string, values []string) {
	e := d.current()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.message.WrittenHeaders == nil {
		e.message.WrittenHeaders = make(http.Header)
	}
	for _, value := range values {
		e.message.WrittenHeaders[name] = append(e.message.WrittenHeaders[name], safeField(name, value))
	}
	switch name {
	case ":method":
		e.message.Protocol = "HTTP/2.0"
	case "Host":
		e.message.Protocol = "HTTP/1.1"
	}
}

func (d *dispatch) headersWritten() {
	e := d.current()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.message.HeadersWritten = true
}

func (d *dispatch) wroteRequest(info httptrace.WroteRequestInfo) {
	e := d.current()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.finishBody(false)
	if info.Err != nil {
		e.message.WriteState = "failed"
	} else {
		e.message.WriteState = "written"
	}
	if e.message.Outcome != "started" {
		e.persist()
	}
}
