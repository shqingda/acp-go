// Package jsonrpc implements JSON-RPC 2.0 over a byte stream that carries one
// message per line, as ACP's stdio transport does.
//
// It is deliberately small: no batches (a batch is answered with an
// invalid-request error), IDs are strings or integers only, and cancellation
// uses ACP's "$/cancel_request" notification. It knows nothing about ACP
// methods; package acp builds the typed protocol on top of it.
//
// # Concurrency
//
// A Conn runs two goroutines. The read loop decodes messages, delivers
// responses to waiting calls, and appends requests and notifications to an
// unbounded queue. The dispatcher takes them off the queue in wire order: it
// runs a notification handler to completion before it looks at the next
// message, and it starts each request handler on its own goroutine. So
// notification handlers see notifications in order, and a request handler
// starts only after every notification received before the request has been
// handled. Request handlers run concurrently with each other and with later
// notifications.
//
// Because responses bypass the queue, a handler may call Call on the same
// connection without deadlocking.
package jsonrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// CancelRequestMethod is the notification that cancels a request the sender
// issued earlier. Its params are {"requestId": <id>}.
const CancelRequestMethod = "$/cancel_request"

// Request is an inbound request or notification. ID is nil for a
// notification.
type Request struct {
	ID     *ID
	Method string
	Params json.RawMessage
}

// IsNotification reports whether r expects no response.
func (r *Request) IsNotification() bool { return r.ID == nil }

// Handler handles inbound requests and notifications.
//
// For a request, the returned result is encoded as the response's result, or
// the returned error becomes the response's error: an *Error (or an error
// wrapping one) is sent as is, a context cancellation of ctx becomes
// CodeRequestCancelled, and any other error becomes CodeInternalError. For a
// notification, the return values are ignored apart from logging the error.
//
// ctx is cancelled when the peer cancels the request, or when the connection
// shuts down.
type Handler interface {
	Handle(ctx context.Context, req *Request) (result any, err error)
}

// HandlerFunc adapts a function to the Handler interface.
type HandlerFunc func(ctx context.Context, req *Request) (any, error)

// Handle calls f(ctx, req).
func (f HandlerFunc) Handle(ctx context.Context, req *Request) (any, error) { return f(ctx, req) }

// Option configures a Conn.
type Option func(*Conn)

// WithLogger sets the logger for protocol problems, such as malformed lines
// or responses to unknown IDs. The default discards everything.
func WithLogger(l *slog.Logger) Option {
	return func(c *Conn) { c.log = l }
}

// Conn is a JSON-RPC 2.0 connection. Create one with NewConn and start it
// with Start. All methods are safe for concurrent use.
type Conn struct {
	r   io.Reader
	w   io.Writer
	log *slog.Logger

	writeMu sync.Mutex

	nextID atomic.Int64

	mu       sync.Mutex
	pending  map[ID]chan *response     // outbound calls waiting for a response
	inflight map[ID]context.CancelFunc // inbound requests being handled
	started  bool

	queue *queue

	// baseCtx is the parent of every handler context. It is cancelled after
	// the dispatcher has drained the queue, or by Close.
	baseCtx    context.Context
	cancelBase context.CancelFunc

	readDone chan struct{} // closed when the read loop exits
	allDone  chan struct{} // closed when the dispatcher has also exited
	err      error         // why the read loop exited; set before readDone closes

	closeOnce sync.Once
}

// NewConn returns a connection that reads messages from r and writes them to
// w. It does not read anything until Start is called, but Call and Notify
// can be used right away to send.
func NewConn(r io.Reader, w io.Writer, opts ...Option) *Conn {
	c := &Conn{
		r:        r,
		w:        w,
		log:      slog.New(slog.DiscardHandler),
		pending:  make(map[ID]chan *response),
		inflight: make(map[ID]context.CancelFunc),
		queue:    newQueue(),
		readDone: make(chan struct{}),
		allDone:  make(chan struct{}),
	}
	c.baseCtx, c.cancelBase = context.WithCancel(context.Background())
	for _, o := range opts {
		o(c)
	}
	return c
}

// Start begins reading messages and dispatching them to h. It returns
// immediately. Calling Start twice panics.
//
// Start is separate from NewConn so that the code that owns h can finish
// wiring itself to the Conn before the first message arrives.
func (c *Conn) Start(h Handler) {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		panic("jsonrpc: Conn.Start called twice")
	}
	c.started = true
	c.mu.Unlock()

	go c.readLoop()
	go c.dispatch(h)
}

// Done returns a channel that is closed once the connection has stopped
// reading. Calls fail with ErrClosed from then on.
func (c *Conn) Done() <-chan struct{} { return c.readDone }

// Wait blocks until the read loop has stopped and every queued notification
// has been dispatched, and returns the reason the read loop stopped:
// ErrClosed for a clean end of input or Close, or the read error.
func (c *Conn) Wait() error {
	<-c.allDone
	return c.err
}

// Err returns why the connection stopped reading, or nil while it is still
// running.
func (c *Conn) Err() error {
	select {
	case <-c.readDone:
		return c.err
	default:
		return nil
	}
}

// Close cancels in-flight handlers and closes the reader and writer if they
// implement io.Closer. Closing the reader is what stops the read loop, so a
// reader that is not an io.Closer keeps the read loop running until it
// returns an error or EOF.
func (c *Conn) Close() error {
	var errs []error
	c.closeOnce.Do(func() {
		c.cancelBase()
		if wc, ok := c.w.(io.Closer); ok {
			errs = append(errs, wc.Close())
		}
		if rc, ok := c.r.(io.Closer); ok && !sameObject(c.r, c.w) {
			errs = append(errs, rc.Close())
		}
	})
	return errors.Join(errs...)
}

// sameObject reports whether r and w are the same value, such as one
// net.Conn passed as both. Comparing interfaces panics when the dynamic type
// is not comparable, which then simply means "not the same".
func sameObject(r io.Reader, w io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return any(r) == any(w)
}

// Call sends a request and waits for its response, decoding the result into
// result unless result is nil.
//
// If ctx ends first, Call sends CancelRequestMethod for the request, stops
// waiting, and returns ctx.Err(). A late response is then dropped. If the
// peer answers with an error, Call returns it as an *Error.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	select {
	case <-c.readDone:
		return c.closedErr()
	default:
	}

	id := Int64ID(c.nextID.Add(1))
	ch := make(chan *response, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.write(&wireMessage{ID: &id, Method: method, Params: params}); err != nil {
		c.forget(id)
		return err
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if result == nil {
			return nil
		}
		if err := json.Unmarshal(resp.result, result); err != nil {
			return fmt.Errorf("jsonrpc: decoding result of %s: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		// Best effort: the peer may be gone, or may ignore it.
		_ = c.Notify(context.Background(), CancelRequestMethod, map[string]ID{"requestId": id})
		return ctx.Err()
	case <-c.readDone:
		c.forget(id)
		return c.closedErr()
	}
}

// Notify sends a notification. It returns once the message is written.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.write(&wireMessage{Method: method, Params: params})
}

func (c *Conn) forget(id ID) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Conn) closedErr() error {
	if c.err == nil || errors.Is(c.err, ErrClosed) {
		return ErrClosed
	}
	return fmt.Errorf("%w: %w", ErrClosed, c.err)
}

// write encodes m as one line and writes it.
func (c *Conn) write(m *wireMessage) error {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("jsonrpc: encoding message: %w", err)
	}
	// encoding/json escapes control characters in strings, so b has no
	// newline in it and the line framing holds.
	b = append(b, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.w.Write(b); err != nil {
		return fmt.Errorf("jsonrpc: writing message: %w", err)
	}
	return nil
}

// inbound is a request or notification waiting for the dispatcher.
type inbound struct {
	req    *Request
	ctx    context.Context // request context; nil for notifications
	cancel context.CancelFunc
}

func (c *Conn) readLoop() {
	br := bufio.NewReader(c.r)
	var err error
	for {
		// ReadBytes has no line-length limit, unlike bufio.Scanner, whose
		// default 64 KiB cap a large tool output or embedded file would hit.
		var line []byte
		line, err = br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			c.handleLine(line)
		}
		if err != nil {
			break
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, fs.ErrClosed) {
		err = ErrClosed
	}
	c.err = err
	close(c.readDone)
	c.queue.close()
}

func (c *Conn) handleLine(line []byte) {
	line = bytes.TrimSpace(line)
	if line[0] == '[' {
		c.replyError(nil, NewError(CodeInvalidRequest, "batch requests are not supported"))
		return
	}
	var m rawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		c.log.Warn("jsonrpc: malformed message", "error", err)
		c.replyError(nil, NewError(CodeParseError, "parse error"))
		return
	}
	if m.JSONRPC != "2.0" {
		c.replyError(nil, NewError(CodeInvalidRequest, `"jsonrpc" must be "2.0"`))
		return
	}

	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	var id ID
	if hasID {
		if err := json.Unmarshal(m.ID, &id); err != nil {
			c.replyError(nil, NewError(CodeInvalidRequest, err.Error()))
			return
		}
	}

	switch {
	case m.Method != "" && m.Result == nil && m.Error == nil:
		if len(m.ID) > 0 && !hasID {
			c.replyError(nil, NewError(CodeInvalidRequest, "request ID must not be null"))
			return
		}
		if !hasID {
			c.enqueueNotification(m.Method, m.Params)
			return
		}
		c.enqueueRequest(id, m.Method, m.Params)
	case m.Method == "" && (m.Result != nil || m.Error != nil):
		c.deliverResponse(hasID, id, &m)
	default:
		if hasID {
			c.replyError(&id, NewError(CodeInvalidRequest, "invalid request"))
		} else {
			c.replyError(nil, NewError(CodeInvalidRequest, "invalid request"))
		}
	}
}

func (c *Conn) enqueueNotification(method string, params json.RawMessage) {
	if method == CancelRequestMethod {
		// Handled here, not in the dispatcher, so that a cancellation is
		// not stuck behind the work it is meant to stop.
		var p struct {
			RequestID ID `json:"requestId"`
		}
		if err := json.Unmarshal(params, &p); err == nil && p.RequestID.IsValid() {
			c.mu.Lock()
			cancel := c.inflight[p.RequestID]
			c.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
		return
	}
	c.queue.push(&inbound{req: &Request{Method: method, Params: params}})
}

func (c *Conn) enqueueRequest(id ID, method string, params json.RawMessage) {
	// The request context exists from the moment the request is read, so a
	// cancellation that arrives while the request is still queued counts.
	ctx, cancel := context.WithCancel(c.baseCtx)
	c.mu.Lock()
	if _, dup := c.inflight[id]; dup {
		c.mu.Unlock()
		cancel()
		c.replyError(&id, NewError(CodeInvalidRequest, "duplicate request ID "+id.String()))
		return
	}
	c.inflight[id] = cancel
	c.mu.Unlock()
	c.queue.push(&inbound{req: &Request{ID: &id, Method: method, Params: params}, ctx: ctx, cancel: cancel})
}

func (c *Conn) deliverResponse(hasID bool, id ID, m *rawMessage) {
	if !hasID {
		// An error response to something we sent that the peer could not
		// even parse. There is no call to give it to.
		if m.Error != nil {
			c.log.Warn("jsonrpc: peer reported an error without an ID", "code", m.Error.Code, "message", m.Error.Message)
		}
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch == nil {
		c.log.Debug("jsonrpc: response to unknown or cancelled request", "id", id.String())
		return
	}
	ch <- &response{result: m.Result, err: m.Error}
}

func (c *Conn) dispatch(h Handler) {
	defer close(c.allDone)
	defer c.cancelBase()
	for {
		m, ok := c.queue.pop()
		if !ok {
			return
		}
		if m.req.IsNotification() {
			if _, err := c.call(c.baseCtx, h, m.req); err != nil {
				c.log.Debug("jsonrpc: notification handler failed", "method", m.req.Method, "error", err)
			}
			continue
		}
		go c.serve(h, m)
	}
}

func (c *Conn) serve(h Handler, m *inbound) {
	id := *m.req.ID
	defer func() {
		m.cancel()
		c.mu.Lock()
		delete(c.inflight, id)
		c.mu.Unlock()
	}()
	result, err := c.call(m.ctx, h, m.req)
	if err != nil {
		c.replyError(&id, toError(m.ctx, err))
		return
	}
	resp := &wireMessage{ID: &id, Result: result, hasResult: true}
	if werr := c.write(resp); werr != nil {
		c.log.Debug("jsonrpc: writing response failed", "id", id.String(), "error", werr)
	}
}

// call runs the handler and turns a panic into an internal error, so that one
// bad handler cannot take the whole connection down.
func (c *Conn) call(ctx context.Context, h Handler, req *Request) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			c.log.Error("jsonrpc: handler panicked", "method", req.Method, "panic", p, "stack", string(debug.Stack()))
			result, err = nil, NewError(CodeInternalError, fmt.Sprintf("handler panicked: %v", p))
		}
	}()
	return h.Handle(ctx, req)
}

func toError(ctx context.Context, err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return NewError(CodeRequestCancelled, "request cancelled")
	}
	return NewError(CodeInternalError, err.Error())
}

func (c *Conn) replyError(id *ID, e *Error) {
	if err := c.write(&wireMessage{ID: id, Error: e, nullID: id == nil}); err != nil {
		c.log.Debug("jsonrpc: writing error response failed", "error", err)
	}
}

// response is what the read loop hands to a waiting Call.
type response struct {
	result json.RawMessage
	err    *Error
}

// rawMessage is the decoding shape of any message. ID stays raw so that an
// absent ID and an explicit null can be told apart.
type rawMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *Error          `json:"error"`
}

// wireMessage is the encoding shape of any message.
type wireMessage struct {
	ID     *ID
	Method string
	Params any
	Result any
	Error  *Error

	hasResult bool // write "result" even when Result is nil (as null)
	nullID    bool // write "id": null (error responses to unparseable input)
}

// MarshalJSON writes exactly the members the message kind needs.
func (m *wireMessage) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0"`)
	writeMember := func(name string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.WriteString(`,"` + name + `":`)
		buf.Write(b)
		return nil
	}
	if m.ID != nil {
		if err := writeMember("id", m.ID); err != nil {
			return nil, err
		}
	} else if m.nullID {
		buf.WriteString(`,"id":null`)
	}
	if m.Method != "" {
		if err := writeMember("method", m.Method); err != nil {
			return nil, err
		}
		if m.Params != nil {
			if err := writeMember("params", m.Params); err != nil {
				return nil, err
			}
		}
	}
	if m.Error != nil {
		if err := writeMember("error", m.Error); err != nil {
			return nil, err
		}
	} else if m.hasResult {
		if err := writeMember("result", m.Result); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
