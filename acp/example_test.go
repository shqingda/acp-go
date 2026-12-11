package acp_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"os/exec"
	"time"

	"github.com/shqingda/acp-go/acp"
)

// printer is a minimal Client: it prints the agent's reply as it streams in
// and reports when the turn ends. The connection calls SessionUpdate for one
// notification at a time, in order, so it needs no lock.
type printer struct {
	idle chan acp.StopReason
}

func newPrinter() *printer { return &printer{idle: make(chan acp.StopReason, 1)} }

func (p *printer) SessionUpdate(ctx context.Context, n *acp.UpdateSessionNotification) error {
	switch u := n.Update.Variant.(type) {
	case *acp.AgentMessageChunk:
		if text, ok := u.Content.Text(); ok {
			fmt.Print(text)
		}
	case *acp.StateUpdate:
		// In ACP v2 a turn ends when the session goes idle.
		if idle, ok := u.Variant.(*acp.IdleStateUpdate); ok && idle.StopReason != nil {
			p.idle <- *idle.StopReason
		}
	}
	return nil
}

func (p *printer) RequestPermission(ctx context.Context, req *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
	return acp.CancelledOutcome(), nil
}

// Start an agent as a subprocess and run one turn. The agent here is the
// echo agent from this repository; any ACP v2 agent command works the same
// way, for example "npx -y @agentclientprotocol/codex-acp".
func ExampleStartAgent() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	client := newPrinter()
	proc, err := acp.StartAgent(exec.Command("go", "run", "github.com/shqingda/acp-go/examples/echoagent"), client)
	if err != nil {
		log.Fatal(err)
	}
	defer proc.Close()

	if _, err := proc.Initialize(ctx, &acp.InitializeRequest{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "example", Version: "1.0.0"},
	}); err != nil {
		log.Fatal(err)
	}
	sess, err := proc.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/tmp"})
	if err != nil {
		log.Fatal(err)
	}
	// session/prompt only acknowledges the prompt; the reply streams in as
	// session/update notifications.
	if _, err := proc.Prompt(ctx, &acp.PromptRequest{
		SessionID: sess.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock("hello from Go")},
	}); err != nil {
		log.Fatal(err)
	}
	select {
	case reason := <-client.idle:
		fmt.Println("\nstop reason:", reason)
	case <-ctx.Done():
		log.Fatal("the turn did not end")
	}
	// Output:
	// hello from Go
	// stop reason: end_turn
}

// greeter is a minimal Agent: it answers each prompt with a greeting.
type greeter struct {
	conn *acp.AgentConn
}

func (g *greeter) Initialize(ctx context.Context, req *acp.InitializeRequest) (*acp.InitializeResponse, error) {
	if req.ProtocolVersion < acp.CurrentProtocolVersion {
		return nil, acp.NewUnsupportedProtocolVersion(req.ProtocolVersion, acp.CurrentProtocolVersion)
	}
	return &acp.InitializeResponse{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "greeter", Version: "1.0.0"},
	}, nil
}

func (g *greeter) NewSession(ctx context.Context, req *acp.NewSessionRequest) (*acp.NewSessionResponse, error) {
	return &acp.NewSessionResponse{SessionID: "session-1"}, nil
}

// Prompt acknowledges the prompt at once and runs the turn in the
// background. The turn uses its own context: ctx ends when Prompt returns.
func (g *greeter) Prompt(ctx context.Context, req *acp.PromptRequest) (*acp.PromptResponse, error) {
	var name string
	for _, block := range req.Prompt {
		if text, ok := block.Text(); ok {
			name += text
		}
	}
	go func() {
		ctx := context.Background()
		update := func(u acp.SessionUpdateVariant) {
			_ = g.conn.SessionUpdate(ctx, &acp.UpdateSessionNotification{
				SessionID: req.SessionID,
				Update:    acp.SessionUpdate{Variant: u},
			})
		}
		update(&acp.StateUpdate{Variant: &acp.RunningStateUpdate{}})
		update(&acp.AgentMessageChunk{MessageID: "reply-1", Content: acp.TextBlock("Hello, " + name + "!")})
		update(&acp.StateUpdate{Variant: &acp.IdleStateUpdate{StopReason: acp.Ptr(acp.StopReasonEndTurn)}})
	}()
	return &acp.PromptResponse{MessageID: "prompt-1"}, nil
}

func (g *greeter) CancelSession(ctx context.Context, n *acp.CancelSessionNotification) error {
	return nil // this agent's turns are too short to cancel
}

// Implement an agent. A real agent serves on stdio:
//
//	conn := acp.NewAgentConn(os.Stdin, os.Stdout)
//	err := conn.Serve(&greeter{conn: conn})
//
// This example connects it to a client in the same process instead, over
// pipes.
func ExampleNewAgentConn() {
	toAgent, fromClient := io.Pipe()
	toClient, fromAgent := io.Pipe()

	agentConn := acp.NewAgentConn(toAgent, fromAgent)
	agentConn.Start(&greeter{conn: agentConn})
	defer agentConn.Close()

	client := newPrinter()
	conn := acp.NewClientConn(toClient, fromClient, client)
	defer conn.Close()

	ctx := context.Background()
	info, err := conn.Initialize(ctx, &acp.InitializeRequest{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "example", Version: "1.0.0"},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("connected to %s, protocol v%d\n", info.Info.Name, info.ProtocolVersion)

	sess, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/tmp"})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, &acp.PromptRequest{
		SessionID: sess.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock("Gopher")},
	}); err != nil {
		log.Fatal(err)
	}
	fmt.Println("\nstop reason:", <-client.idle)

	// Methods the agent does not implement are answered with "method not
	// found".
	_, err = conn.ListSessions(ctx, &acp.ListSessionsRequest{})
	fmt.Println(err)
	// Output:
	// connected to greeter, protocol v2
	// Hello, Gopher!
	// stop reason: end_turn
	// jsonrpc error -32601: method not found: session/list
}
