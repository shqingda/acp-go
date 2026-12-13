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

	writeMu sync.Mutex // 只串行写完整帧，不覆盖编码或等待响应的时间

	nextID atomic.Int64

	mu       sync.Mutex
	pending  map[ID]chan *response     // 本端发起的调用，等待对端回复
	inflight map[ID]context.CancelFunc // 对端发来的请求，入队前就可以取消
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
		// 本地已停止等待。对端可能已退出或忽略取消通知。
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
	b, err := m.encodeLine()
	if err != nil {
		return fmt.Errorf("jsonrpc: encoding message: %w", err)
	}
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
	var m rawMessage
	id, err := m.decode(line, c.log)
	if err != nil {
		c.replyError(nil, err)
		return
	}
	hasID := id.IsValid()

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
		// 取消直接在读循环中处理，否则可能排在它要打断的工作之后。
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
	// 先登记再入队，确保排队期间收到的取消也能传给处理器。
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

// dispatch 顺序执行通知，遇到请求则并发处理。退出时不等待已启动的请求返回。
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
