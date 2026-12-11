package acp

import (
	"context"
	"io"

	"github.com/shqingda/acp-go/jsonrpc"
)

// ClientConn is the client's end of a connection to an agent. Its methods
// (Initialize, NewSession, Prompt, ...) send requests to the agent; the
// agent's requests and notifications go to the Client given to
// NewClientConn. It is safe for concurrent use.
type ClientConn struct {
	rpc    *jsonrpc.Conn
	client Client
}

// NewClientConn connects client to an agent that reads what is written to w
// and writes to r, and starts reading. For an agent subprocess, r is its
// stdout and w its stdin; StartAgent does that wiring.
//
// Notification handlers (SessionUpdate and the like) run one at a time, in
// the order the agent sent them. Request handlers (RequestPermission and the
// like) each run on their own goroutine, after every notification that
// arrived before the request. So by the time a permission request for a tool
// call reaches the client, the updates announcing that tool call have been
// handled.
func NewClientConn(r io.Reader, w io.Writer, client Client, opts ...Option) *ClientConn {
	c := &ClientConn{rpc: newRPC(r, w, opts), client: client}
	c.rpc.Start(jsonrpc.HandlerFunc(func(ctx context.Context, req *jsonrpc.Request) (any, error) {
		return dispatchClient(ctx, c.client, req.Method, req.Params)
	}))
	return c
}

// CallExtension sends an extension request, whose method name must start
// with "_", and decodes its result into result unless result is nil.
func (c *ClientConn) CallExtension(ctx context.Context, method string, params, result any) error {
	return c.rpc.Call(ctx, method, params, result)
}

// NotifyExtension sends an extension notification.
func (c *ClientConn) NotifyExtension(ctx context.Context, method string, params any) error {
	return c.rpc.Notify(ctx, method, params)
}

// Done is closed when the agent's side of the connection has closed.
func (c *ClientConn) Done() <-chan struct{} { return c.rpc.Done() }

// Wait blocks until the connection has stopped and all queued notifications
// have been handled, and returns why it stopped.
func (c *ClientConn) Wait() error { return c.rpc.Wait() }

// Close closes the connection's reader and writer, if they can be closed,
// and cancels the contexts of running handlers.
func (c *ClientConn) Close() error { return c.rpc.Close() }

// Unwrap returns the underlying JSON-RPC connection, for sending messages
// this package has no method for.
func (c *ClientConn) Unwrap() *jsonrpc.Conn { return c.rpc }
