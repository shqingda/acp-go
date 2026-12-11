package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shqingda/acp-go/acp"
)

// lockedBuffer is a bytes.Buffer that the agent's stderr copier and the
// client's log can write to at the same time.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestChatWithEchoAgent runs the chat client against the echo agent as a
// real subprocess, over stdio.
func TestChatWithEchoAgent(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "echoagent")
	build := exec.Command("go", "build", "-o", bin, "../echoagent")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build echoagent: %v\n%s", err, out)
	}
	var stdout, stderr lockedBuffer
	res, err := run(context.Background(), config{
		agent:   bin,
		cwd:     t.TempDir(),
		prompt:  "ask permission please",
		yes:     true,
		timeout: 30 * time.Second,
	}, &stdout, &stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("%v\nstderr:\n%s", err, stderr.String())
	}
	if res.stopReason != acp.StopReasonEndTurn {
		t.Fatalf("stop reason %q", res.stopReason)
	}
	if stdout.String() != "ask permission please" {
		t.Fatalf("stdout %q", stdout.String())
	}
}

// TestChatEndToEnd talks to a real agent. It runs only when ACP_E2E_AGENT
// holds the agent's command line, for example:
//
//	ACP_E2E_AGENT="npx -y @agentclientprotocol/claude-agent-acp" go test -run EndToEnd -v ./examples/chat
func TestChatEndToEnd(t *testing.T) {
	agent := os.Getenv("ACP_E2E_AGENT")
	if agent == "" {
		t.Skip("set ACP_E2E_AGENT to run against a real agent")
	}
	var stdout, stderr lockedBuffer
	res, err := run(context.Background(), config{
		agent:   agent,
		cwd:     t.TempDir(),
		prompt:  "Reply with exactly the word: pong",
		yes:     true,
		timeout: 3 * time.Minute,
	}, &stdout, &stderr, strings.NewReader(""))
	t.Logf("stderr:\n%s", stderr.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("agent %s %s, protocol v%d, stop reason %s, reply %q",
		res.agentInfo.Name, res.agentInfo.Version, res.protocolVersion, res.stopReason, res.reply)
	if res.protocolVersion != 2 {
		t.Fatalf("protocol version %d", res.protocolVersion)
	}
	if res.stopReason != acp.StopReasonEndTurn || !strings.Contains(strings.ToLower(res.reply), "pong") {
		t.Fatalf("unexpected turn result: %q, %q", res.stopReason, res.reply)
	}
}
