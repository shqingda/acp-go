package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/shqingda/acp-go/acp"
	"github.com/shqingda/acp-go/state"
)

// testClient records updates into a state.Session and signals each turn end.
type testClient struct {
	mu       sync.Mutex
	sessions map[acp.SessionID]*state.Session
	idle     chan acp.StopReason
	allow    bool
	asked    int
}

func (c *testClient) SessionUpdate(ctx context.Context, n *acp.UpdateSessionNotification) error {
	c.mu.Lock()
	s := c.sessions[n.SessionID]
	if s == nil {
		s = state.New(n.SessionID)
		c.sessions[n.SessionID] = s
	}
	err := s.Apply(n)
	reason, idle := s.Idle()
	c.mu.Unlock()
	if _, isState := n.Update.Variant.(*acp.StateUpdate); isState && idle {
		c.idle <- reason
	}
	return err
}

func (c *testClient) RequestPermission(ctx context.Context, p *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	// The tool call update sent before the request has been applied
	// already: notifications are handled before later requests start.
	subj := p.Subject.Variant.(*acp.ToolCallPermissionSubject)
	if _, ok := c.sessions[p.SessionID].ToolCalls[subj.ToolCall.ToolCallID]; !ok {
		return nil, errors.New("tool call not seen before the permission request")
	}
	if c.allow {
		return acp.SelectedOutcome("allow"), nil
	}
	return acp.SelectedOutcome("reject"), nil
}

func connect(t *testing.T, delay time.Duration, allow bool) (*acp.ClientConn, *testClient) {
	t.Helper()
	cr, aw := io.Pipe() // agent -> client
	ar, cw := io.Pipe() // client -> agent
	agentConn := acp.NewAgentConn(ar, aw)
	agentConn.Start(newEchoAgent(agentConn, delay))

	tc := &testClient{sessions: map[acp.SessionID]*state.Session{}, idle: make(chan acp.StopReason, 4), allow: allow}
	client := acp.NewClientConn(cr, cw, tc)
	t.Cleanup(func() {
		client.Close()
		agentConn.Close()
	})
	return client, tc
}

func waitIdle(t *testing.T, tc *testClient) acp.StopReason {
	t.Helper()
	select {
	case r := <-tc.idle:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not end")
		return ""
	}
}

func setup(t *testing.T, c *acp.ClientConn) acp.SessionID {
	t.Helper()
	ctx := context.Background()
	info, err := c.Initialize(ctx, &acp.InitializeRequest{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "test", Version: "0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.ProtocolVersion != 2 {
		t.Fatalf("protocol version %d", info.ProtocolVersion)
	}
	sess, err := c.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/tmp"})
	if err != nil {
		t.Fatal(err)
	}
	return sess.SessionID
}

func TestPromptTurn(t *testing.T) {
	c, tc := connect(t, time.Millisecond, true)
	sid := setup(t, c)

	res, err := c.Prompt(context.Background(), &acp.PromptRequest{SessionID: sid, Prompt: []acp.ContentBlock{acp.TextBlock("hello brave new world")}})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitIdle(t, tc); r != acp.StopReasonEndTurn {
		t.Fatalf("stop reason %q", r)
	}

	tc.mu.Lock()
	defer tc.mu.Unlock()
	s := tc.sessions[sid]
	if s.Messages[res.MessageID] == nil || s.Messages[res.MessageID].Role != state.RoleUser {
		t.Fatal("the user message was not echoed with the returned ID")
	}
	var agentText string
	for _, e := range s.Timeline {
		if m := s.Messages[acp.MessageID(e.ID)]; m != nil && m.Role == state.RoleAgent {
			agentText = m.Text()
		}
	}
	if agentText != "hello brave new world" {
		t.Fatalf("agent said %q", agentText)
	}
}

func TestPermission(t *testing.T) {
	for _, allow := range []bool{true, false} {
		c, tc := connect(t, time.Millisecond, allow)
		sid := setup(t, c)
		if _, err := c.Prompt(context.Background(), &acp.PromptRequest{SessionID: sid, Prompt: []acp.ContentBlock{acp.TextBlock("needs permission")}}); err != nil {
			t.Fatal(err)
		}
		r := waitIdle(t, tc)
		want := acp.StopReasonEndTurn
		if !allow {
			want = acp.StopReasonRefusal
		}
		if r != want {
			t.Fatalf("allow=%v: stop reason %q, want %q", allow, r, want)
		}
		tc.mu.Lock()
		if tc.asked != 1 {
			t.Fatalf("asked %d times", tc.asked)
		}
		tc.mu.Unlock()
	}
}

func TestCancel(t *testing.T) {
	c, tc := connect(t, 50*time.Millisecond, true)
	sid := setup(t, c)
	ctx := context.Background()
	if _, err := c.Prompt(ctx, &acp.PromptRequest{SessionID: sid, Prompt: []acp.ContentBlock{acp.TextBlock("a b c d e f g h i j")}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(70 * time.Millisecond)
	if err := c.CancelSession(ctx, &acp.CancelSessionNotification{SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	if r := waitIdle(t, tc); r != acp.StopReasonCancelled {
		t.Fatalf("stop reason %q", r)
	}
}

func TestErrorsAndOptionalMethods(t *testing.T) {
	c, _ := connect(t, time.Millisecond, true)
	ctx := context.Background()
	setup(t, c)

	_, err := c.Prompt(ctx, &acp.PromptRequest{SessionID: "nope", Prompt: []acp.ContentBlock{acp.TextBlock("x")}})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeResourceNotFound {
		t.Fatalf("unknown session: %v", err)
	}

	// session/list is optional and echoagent does not implement it.
	if _, err := c.ListSessions(ctx, nil); !errors.As(err, &e) || e.Code != acp.ErrorCodeMethodNotFound {
		t.Fatalf("list: %v", err)
	}
	// session/close is implemented.
	sid := setup(t, c)
	if _, err := c.CloseSession(ctx, &acp.CloseSessionRequest{SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	// An extension request nobody handles.
	if err := c.CallExtension(ctx, "_x/ping", map[string]any{}, nil); !errors.As(err, &e) || e.Code != acp.ErrorCodeMethodNotFound {
		t.Fatalf("extension: %v", err)
	}
}

func TestOldProtocolVersionIsRejected(t *testing.T) {
	c, _ := connect(t, time.Millisecond, true)
	_, err := c.Initialize(context.Background(), &acp.InitializeRequest{ProtocolVersion: 1, Info: acp.Implementation{Name: "old", Version: "0"}})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeUnsupportedProtocolVersion {
		t.Fatalf("got %v", err)
	}
}
