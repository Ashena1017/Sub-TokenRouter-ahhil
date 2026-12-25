package upstream

import (
	"errors"
	"io"
	"net/http"
	"sync"
)

// body_lifetime.go fences request-reference retirement against asynchronous HTTP
// readers. Successful response headers do not prove that a transport has stopped
// reading the request, and Close may overlap a blocked Read. The lease counts each
// original or replay reader until its Close and every admitted Read have returned.
// Read buffers remain immutable and are never returned to a shared pool here.
//
// The response-reading goroutine calls Release after useful output is delivered and
// transparent retry has ended. Release succeeds only after transport readers finish;
// it then drops replay factories that otherwise capture the original bytes. Cleanup
// callbacks remain on that response goroutine, avoiding unsynchronized mutation of
// preparation variables from a transport goroutine. Late transport closure permits
// a later response event to complete retirement without blocking either participant.

// BodyLease coordinates request reader ownership with response-side reference retirement.
type BodyLease struct {
	mu        sync.Mutex     // guards readers and replay factories
	readers   int            // readers not closed and drained
	released  bool           // replay factories already retired
	factories []*bodyFactory // transport-owned replay creation handles
}

// bodyFactory retains one original HTTP replay factory until reference retirement.
type bodyFactory struct{ create func() (io.ReadCloser, error) } // immutable body replay constructor

// leasedBody retains its underlying reader until Close and admitted Reads finish.
type leasedBody struct {
	lease     *BodyLease    // shared attempt retirement fence
	mu        sync.Mutex    // guards reader and read counters
	reader    io.ReadCloser // borrowed immutable body reader
	reading   int           // currently executing underlying reads
	closing   bool          // underlying close already initiated
	closed    bool          // underlying close completed flag
	retired   bool          // lease reader count already released
	closeOnce sync.Once     // underlying close ownership guard
	closeErr  error         // first underlying close result
}

// Track replaces a new request's body and replay constructor with ownership wrappers.
// Call before transport dispatch and do not mutate its body afterward. Each replay
// independently acquires a reader count before the transport can consume its bytes.
//
// Replay creation and Release share the lease mutex, so a replay either acquires its
// reader ownership before retirement or receives an error afterward. Transport-owned
// request objects keep callable factories, but retirement clears the factories' body
// references. The caller creates all tracked requests before declaring useful output
// delivered; tracking another request after successful Release is outside this lease's
// lifecycle and would reintroduce a body after retries have ended.
func (lease *BodyLease) Track(request *http.Request) {
	if lease == nil || request == nil {
		return
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if request.Body != nil && request.Body != http.NoBody {
		lease.readers++
		request.Body = &leasedBody{lease: lease, reader: request.Body}
	}
	if request.GetBody != nil {
		factory := &bodyFactory{create: request.GetBody}
		lease.factories = append(lease.factories, factory)
		request.GetBody = func() (io.ReadCloser, error) {
			lease.mu.Lock()
			defer lease.mu.Unlock()
			if lease.released || factory.create == nil {
				return nil, errors.New("request replay ended after delivered output")
			}
			reader, err := factory.create()
			if err != nil {
				return nil, err
			}
			lease.readers++
			return &leasedBody{lease: lease, reader: reader}, nil
		}
	}
}

// Release retires replay factories only after every reader has closed and drained.
// Call exclusively after delivered semantic output makes transparent retries impossible.
// False leaves all factories intact; subsequent response events may safely try again.
//
// Close alone is insufficient because a transport read may still be returning bytes.
// Reader counts drop only after both closure and admitted reads finish. Release checks
// that count under the same mutex used by replay creation, then retires every factory
// together. It never mutates or returns the body storage to a pool, and repeated
// successful calls remain harmless on the response owner's execution goroutine.
func (lease *BodyLease) Release() bool {
	if lease == nil {
		return false
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.readers != 0 {
		return false
	}
	if !lease.released {
		lease.released = true
		for _, factory := range lease.factories {
			factory.create = nil
		}
		lease.factories = nil
	}
	return true
}

// Read holds the underlying reference across an admitted transport read operation.
// Close may run concurrently to interrupt that read. Reader retirement waits for
// both operations to return, even when Close itself finishes first.
func (body *leasedBody) Read(buffer []byte) (int, error) {
	body.mu.Lock()
	if body.closing || body.reader == nil {
		body.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	reader := body.reader
	body.reading++
	body.mu.Unlock()
	n, err := reader.Read(buffer)
	body.mu.Lock()
	body.reading--
	body.retireLocked()
	body.mu.Unlock()
	return n, err
}

// Close closes the original reader once and releases ownership after concurrent reads.
// Repeated callers receive the first close result. No underlying byte storage is
// mutated or pooled when the last reader becomes eligible for garbage collection.
func (body *leasedBody) Close() error {
	body.closeOnce.Do(func() {
		body.mu.Lock()
		body.closing = true
		reader := body.reader
		body.mu.Unlock()
		if reader != nil {
			body.closeErr = reader.Close()
		}
		body.mu.Lock()
		body.closed = true
		body.retireLocked()
		body.mu.Unlock()
	})
	return body.closeErr
}

// retireLocked releases this reader's lease count after closure and active reads finish.
// The body mutex is held by the caller. Lease operations never acquire a body
// mutex, preserving a single lock order across transport and response goroutines.
func (body *leasedBody) retireLocked() {
	if !body.closed || body.reading != 0 || body.retired {
		return
	}
	body.retired = true
	body.reader = nil
	body.lease.mu.Lock()
	body.lease.readers--
	body.lease.mu.Unlock()
}
