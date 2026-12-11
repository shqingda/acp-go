// Command echoagent is a minimal ACP v2 agent over stdio. It echoes each
// prompt back word by word, asks for permission first when the prompt
// contains the word "permission", and stops early on session/cancel.
//
// It shows the agent side of the SDK, and the tests use it to drive a real
// client against a real agent in one process. Try it with the chat example:
//
//	go run ./examples/chat -agent "go run ./examples/echoagent" "hello there"
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shqingda/acp-go/acp"
	"github.com/shqingda/acp-go/jsonrpc"
)

func main() {
	conn := acp.NewAgentConn(os.Stdin, os.Stdout)
	if err := conn.Serve(newEchoAgent(conn, 20*time.Millisecond)); err != nil && !errors.Is(err, jsonrpc.ErrClosed) {
		log.Fatal(err)
	}
}

type echoAgent struct {
	conn  *acp.AgentConn
	delay time.Duration // pause between streamed words

	nextID atomic.Int64

	mu    sync.Mutex
	turns map[acp.SessionID]context.CancelFunc // running turn per session
	known map[acp.SessionID]bool
}

// The required methods, plus the optional ones this agent supports, are
// checked by the compiler here.
var (
	_ acp.Agent               = (*echoAgent)(nil)
	_ acp.CloseSessionHandler = (*echoAgent)(nil)
)

func newEchoAgent(conn *acp.AgentConn, delay time.Duration) *echoAgent {
	return &echoAgent{
		conn:  conn,
		delay: delay,
		turns: map[acp.SessionID]context.CancelFunc{},
		known: map[acp.SessionID]bool{},
	}
}

func (a *echoAgent) id(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, a.nextID.Add(1))
}

func (a *echoAgent) Initialize(ctx context.Context, p *acp.InitializeRequest) (*acp.InitializeResponse, error) {
	if p.ProtocolVersion < acp.CurrentProtocolVersion {
		return nil, acp.NewUnsupportedProtocolVersion(p.ProtocolVersion, acp.CurrentProtocolVersion)
	}
	return &acp.InitializeResponse{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "echoagent", Version: "0.1.0"},
	}, nil
}

func (a *echoAgent) NewSession(ctx context.Context, p *acp.NewSessionRequest) (*acp.NewSessionResponse, error) {
	id := acp.SessionID(a.id("session"))
	a.mu.Lock()
	a.known[id] = true
	a.mu.Unlock()
	return &acp.NewSessionResponse{SessionID: id}, nil
}

func (a *echoAgent) CloseSession(ctx context.Context, p *acp.CloseSessionRequest) (*acp.CloseSessionResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.known[p.SessionID] {
		return nil, acp.NewSessionNotFound(p.SessionID)
	}
	if cancel := a.turns[p.SessionID]; cancel != nil {
		cancel()
	}
	delete(a.known, p.SessionID)
	return &acp.CloseSessionResponse{}, nil
}

// Prompt inserts the user message and returns at once: in ACP v2 the
// response only acknowledges the insertion. The turn runs on its own
// goroutine and reports progress through session updates.
func (a *echoAgent) Prompt(ctx context.Context, p *acp.PromptRequest) (*acp.PromptResponse, error) {
	a.mu.Lock()
	if !a.known[p.SessionID] {
		a.mu.Unlock()
		return nil, acp.NewSessionNotFound(p.SessionID)
	}
	if len(p.Prompt) == 0 {
		a.mu.Unlock()
		return nil, acp.NewInvalidParams("prompt must not be empty")
	}
	// The turn's context must outlive this request, whose context ends
	// when Prompt returns.
	turnCtx, cancel := context.WithCancel(context.Background())
	if prev := a.turns[p.SessionID]; prev != nil {
		prev()
	}
	a.turns[p.SessionID] = cancel
	a.mu.Unlock()

	msgID := acp.MessageID(a.id("user"))
	// Echo the inserted user message, as v2 requires.
	if err := a.update(ctx, p.SessionID, &acp.UserMessage{MessageID: msgID, Content: acp.PatchSet(p.Prompt)}); err != nil {
		cancel()
		return nil, err
	}
	go a.runTurn(turnCtx, cancel, p)
	return &acp.PromptResponse{MessageID: msgID}, nil
}

func (a *echoAgent) CancelSession(ctx context.Context, p *acp.CancelSessionNotification) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cancel := a.turns[p.SessionID]; cancel != nil {
		cancel()
	}
	return nil
}

func (a *echoAgent) update(ctx context.Context, sid acp.SessionID, u acp.SessionUpdateVariant) error {
	return a.conn.SessionUpdate(ctx, &acp.UpdateSessionNotification{
		SessionID: sid,
		Update:    acp.SessionUpdate{Variant: u},
	})
}

func (a *echoAgent) setState(sid acp.SessionID, st acp.StateUpdateVariant) {
	_ = a.update(context.Background(), sid, &acp.StateUpdate{Variant: st})
}

func (a *echoAgent) runTurn(ctx context.Context, cancel context.CancelFunc, p *acp.PromptRequest) {
	defer cancel()
	sid := p.SessionID
	a.setState(sid, &acp.RunningStateUpdate{})

	reason := acp.StopReasonEndTurn
	defer func() {
		a.setState(sid, &acp.IdleStateUpdate{StopReason: &reason})
	}()

	var text strings.Builder
	for _, block := range p.Prompt {
		if t, ok := block.Text(); ok {
			text.WriteString(t)
		}
	}

	if strings.Contains(text.String(), "permission") {
		allowed, err := a.askPermission(ctx, sid)
		if err != nil || !allowed {
			reason = acp.StopReasonCancelled
			if err == nil {
				reason = acp.StopReasonRefusal
			}
			return
		}
	}

	reply := acp.MessageID(a.id("agent"))
	for i, word := range strings.Fields(text.String()) {
		select {
		case <-ctx.Done():
			reason = acp.StopReasonCancelled
			return
		case <-time.After(a.delay):
		}
		if i > 0 {
			word = " " + word
		}
		_ = a.update(ctx, sid, &acp.AgentMessageChunk{MessageID: reply, Content: acp.TextBlock(word)})
	}
}

// askPermission shows a tool call and asks the client whether to run it.
func (a *echoAgent) askPermission(ctx context.Context, sid acp.SessionID) (bool, error) {
	tc := acp.ToolCallUpdate{
		ToolCallID: acp.ToolCallID(a.id("tool")),
		Title:      acp.PatchSet("Echo the prompt"),
		Kind:       acp.PatchSet(acp.ToolKindOther),
	}
	_ = a.update(ctx, sid, &tc)
	resp, err := a.conn.RequestPermission(ctx, &acp.RequestPermissionRequest{
		SessionID: sid,
		Title:     "Allow echoing?",
		Subject:   &acp.RequestPermissionSubject{Variant: &acp.ToolCallPermissionSubject{ToolCall: tc}},
		Options: []acp.PermissionOption{
			{OptionID: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
			{OptionID: "reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
		},
	})
	if err != nil {
		return false, err
	}
	sel, ok := resp.Outcome.Variant.(*acp.SelectedPermissionOutcome)
	status := acp.ToolCallStatusFailed
	if ok && sel.OptionID == "allow" {
		status = acp.ToolCallStatusCompleted
	}
	_ = a.update(ctx, sid, &acp.ToolCallUpdate{ToolCallID: tc.ToolCallID, Status: acp.PatchSet(status)})
	return status == acp.ToolCallStatusCompleted, nil
}
