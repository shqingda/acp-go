package acp

import (
	"context"
	"io"

	"github.com/shqingda/acp-go/jsonrpc"
)

// AgentConn is the agent's end of a connection to a client. Its methods
// (SessionUpdate, RequestPermission, ...) send to the client; the client's
// requests and notifications go to the Agent passed to Serve. It is safe for
// concurrent use.
//
// Creating the connection and serving it are separate steps because an
// agent nearly always needs the connection inside its handlers, to stream
// session updates:
//
//	conn := acp.NewAgentConn(os.Stdin, os.Stdout)
//	agent := &myAgent{conn: conn}
//	if err := conn.Serve(agent); !errors.Is(err, jsonrpc.ErrClosed) {
//		log.Fatal(err)
//	}
type AgentConn struct {
	rpc *jsonrpc.Conn
}

// NewAgentConn returns a connection that reads client messages from r and
// writes to w. Nothing is read until Serve or Start is called.
func NewAgentConn(r io.Reader, w io.Writer, opts ...Option) *AgentConn {
	return &AgentConn{rpc: newRPC(r, w, opts)}
}

// Start begins dispatching client messages to agent and returns at once.
// Handler ordering is as for NewClientConn: notifications (such as
// "session/cancel") one at a time in order, requests concurrently.
func (c *AgentConn) Start(agent Agent) {
	c.rpc.Start(jsonrpc.HandlerFunc(func(ctx context.Context, req *jsonrpc.Request) (any, error) {
		return dispatchAgent(ctx, agent, req.Method, req.Params)
	}))
}

// Serve is Start followed by Wait: it serves the client until the connection
// closes. It returns jsonrpc.ErrClosed when the client closed the
// connection, and the read error otherwise.
func (c *AgentConn) Serve(agent Agent) error {
	c.Start(agent)
	return c.Wait()
}

// CallExtension sends an extension request, whose method name must start
// with "_", and decodes its result into result unless result is nil.
func (c *AgentConn) CallExtension(ctx context.Context, method string, params, result any) error {
	return c.rpc.Call(ctx, method, params, result)
}

// NotifyExtension sends an extension notification.
func (c *AgentConn) NotifyExtension(ctx context.Context, method string, params any) error {
	return c.rpc.Notify(ctx, method, params)
}

// Done is closed when the client's side of the connection has closed.
func (c *AgentConn) Done() <-chan struct{} { return c.rpc.Done() }

// Wait blocks until the connection has stopped and all queued notifications
// have been handled, and returns why it stopped.
func (c *AgentConn) Wait() error { return c.rpc.Wait() }

// Close closes the connection's reader and writer, if they can be closed,
// and cancels the contexts of running handlers.
func (c *AgentConn) Close() error { return c.rpc.Close() }

// Unwrap returns the underlying JSON-RPC connection.
func (c *AgentConn) Unwrap() *jsonrpc.Conn { return c.rpc }
