package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shqingda/acp-go/acp"
	"github.com/shqingda/acp-go/state"
)

// TestOgmaEndToEnd runs whole ACP v2 sessions against Ogma (`ogma --acp`)
// with its offline fixture model, so it needs no login. It runs only when
// ACP_E2E_OGMA points at Ogma's built CLI:
//
//	ACP_E2E_OGMA=~/Projects/ogma/dist/ogma.mjs go test -run Ogma -v ./examples/chat
//
// The first process runs a turn through the chat example: new session,
// prompt, a write_file tool call that needs permission, idle, close. A second
// process resumes the session with a full replay and checks the history.
func TestOgmaEndToEnd(t *testing.T) {
	ogma := os.Getenv("ACP_E2E_OGMA")
	if ogma == "" {
		t.Skip("set ACP_E2E_OGMA to Ogma's dist/ogma.mjs to run against Ogma")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	home, work := ogmaFixtureHome(t)
	agentCmd := strings.Join([]string{"node", ogma, "--acp", "--home", home, "--cwd", work, "--provider", "fixture", "--model", "m"}, " ")
	if strings.ContainsAny(home+work+ogma, " \t") {
		t.Skip("the chat example splits -agent on spaces; paths contain spaces")
	}

	// 1. One turn with the chat example.
	var stdout, stderr lockedBuffer
	res, err := run(context.Background(), config{
		agent:   agentCmd,
		cwd:     work,
		prompt:  "write from acp-go",
		yes:     true,
		timeout: time.Minute,
	}, &stdout, &stderr, strings.NewReader(""))
	t.Logf("stderr:\n%s", stderr.String())
	if err != nil {
		t.Fatal(err)
	}
	if res.protocolVersion != 2 || res.agentInfo.Name != "ogma" {
		t.Fatalf("connected to %s v%d", res.agentInfo.Name, res.protocolVersion)
	}
	if res.stopReason != acp.StopReasonEndTurn {
		t.Fatalf("stop reason %q", res.stopReason)
	}
	if res.permissions != 1 {
		t.Fatalf("answered %d permission requests, want 1", res.permissions)
	}
	if got, err := os.ReadFile(filepath.Join(work, "out.txt")); err != nil || string(got) != "from acp-go" {
		t.Fatalf("out.txt = %q, %v", got, err)
	}
	if !strings.Contains(res.reply, "Wrote out.txt") {
		t.Fatalf("reply %q", res.reply)
	}
	if !res.closed {
		t.Fatal("session/close did not succeed")
	}

	// 2. Resume the session in a new process and replay its history.
	rc := &replayClient{done: make(chan struct{}), running: make(chan struct{}, 1), idle: make(chan acp.StopReason, 1)}
	rc.session = state.New(res.sessionID)
	proc, err := acp.StartAgent(exec.Command("node", ogma, "--acp", "--home", home, "--cwd", work, "--provider", "fixture", "--model", "m"), rc)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := proc.Initialize(ctx, initializeRequest()); err != nil {
		t.Fatal(err)
	}
	if _, err := proc.ResumeSession(ctx, &acp.ResumeSessionRequest{
		SessionID:  res.sessionID,
		Cwd:        acp.AbsolutePath(work),
		ReplayFrom: &acp.ReplayFrom{Variant: &acp.ReplayFromStart{}},
	}); err != nil {
		t.Fatalf("session/resume: %v", err)
	}
	select {
	case <-rc.done:
	case <-ctx.Done():
		t.Fatal("no replay_complete")
	}

	// Read the replayed history under the lock, check it after.
	rc.mu.Lock()
	var userRole state.Role
	var userText string
	if m := rc.session.Messages[res.messageID]; m != nil {
		userRole, userText = m.Role, m.Text()
	}
	completed := 0
	for _, tc := range rc.session.ToolCalls {
		if tc.Status == acp.ToolCallStatusCompleted {
			completed++
		}
	}
	rc.mu.Unlock()
	if userRole != state.RoleUser || userText != "write from acp-go" {
		t.Fatalf("replayed user message %q: role %q, text %q", res.messageID, userRole, userText)
	}
	if completed != 1 {
		t.Fatalf("replayed %d completed tool calls, want 1", completed)
	}
	if _, err := proc.CloseSession(ctx, &acp.CloseSessionRequest{SessionID: res.sessionID}); err != nil {
		t.Fatalf("session/close after resume: %v", err)
	}

	// 3. Cancel a turn: "[slow]" makes the fixture model wait until it is
	// cancelled.
	sess, err := proc.NewSession(ctx, &acp.NewSessionRequest{Cwd: acp.AbsolutePath(work)})
	if err != nil {
		t.Fatal(err)
	}
	rc.mu.Lock()
	rc.other = state.New(sess.SessionID)
	rc.mu.Unlock()
	if _, err := proc.Prompt(ctx, &acp.PromptRequest{SessionID: sess.SessionID, Prompt: []acp.ContentBlock{acp.TextBlock("[slow] take your time")}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rc.running:
	case <-ctx.Done():
		t.Fatal("the slow turn never started running")
	}
	if err := proc.CancelSession(ctx, &acp.CancelSessionNotification{SessionID: sess.SessionID}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-rc.idle:
		if r != acp.StopReasonCancelled {
			t.Fatalf("stop reason after cancel %q, want cancelled", r)
		}
	case <-ctx.Done():
		t.Fatal("the cancelled turn never went idle")
	}
}

// ogmaFixtureHome creates an Ogma home that loads the offline fixture model,
// and an empty workspace.
func ogmaFixtureHome(t *testing.T) (home, work string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, work = filepath.Join(root, "home"), filepath.Join(root, "work")
	for _, d := range []string{home, work} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fixture, err := os.ReadFile("testdata/ogma-fixture.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "fixture.mjs"), fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	config := `{"plugins":[{"path":"fixture.mjs","trusted":true}]}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return home, work
}

// replayClient records a resumed session's replay, and the state of one
// other session.
type replayClient struct {
	mu      sync.Mutex
	session *state.Session // the resumed session
	other   *state.Session // a session started after the resume
	done    chan struct{}  // closed on replay_complete
	once    sync.Once
	running chan struct{}       // the other session started running
	idle    chan acp.StopReason // the other session went idle
}

func (c *replayClient) SessionUpdate(ctx context.Context, n *acp.UpdateSessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.other != nil && n.SessionID == c.other.ID {
		_ = c.other.Apply(n)
		if st, ok := n.Update.Variant.(*acp.StateUpdate); ok {
			switch st.Variant.(type) {
			case *acp.RunningStateUpdate:
				select {
				case c.running <- struct{}{}:
				default:
				}
			case *acp.IdleStateUpdate:
				r, _ := c.other.Idle()
				select {
				case c.idle <- r:
				default:
				}
			}
		}
		return nil
	}
	if n.SessionID != c.session.ID {
		return nil
	}
	if err := c.session.Apply(n); err != nil {
		return err
	}
	if c.session.ReplayComplete {
		c.once.Do(func() { close(c.done) })
	}
	return nil
}

func (c *replayClient) RequestPermission(ctx context.Context, p *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
	return acp.CancelledOutcome(), nil
}
