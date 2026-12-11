// Command chat runs one ACP v2 prompt turn against an agent subprocess and
// streams the reply to stdout.
//
//	go run ./examples/chat -agent "npx -y @agentclientprotocol/claude-agent-acp" "Say hi in one sentence"
//	go run ./examples/chat -agent "npx -y @agentclientprotocol/codex-acp" "Say hi"
//	go run ./examples/chat -agent "go run ./examples/echoagent" "hello"
//
// Tool calls and other progress go to stderr. Permission requests are
// answered on the terminal, or approved automatically with -yes.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shqingda/acp-go/acp"
	"github.com/shqingda/acp-go/state"
)

type config struct {
	agent   string        // command line of the agent
	cwd     string        // session working directory
	prompt  string        // text to send
	yes     bool          // approve permission requests automatically
	timeout time.Duration // limit for the whole run
	verbose bool          // print every update kind
	login   bool          // run the agent's terminal login, then exit
}

func main() {
	var cfg config
	flag.StringVar(&cfg.agent, "agent", "npx -y @agentclientprotocol/claude-agent-acp", "agent command line")
	flag.StringVar(&cfg.cwd, "cwd", "", "session working directory (default: current directory)")
	flag.BoolVar(&cfg.yes, "yes", false, "approve permission requests without asking")
	flag.DurationVar(&cfg.timeout, "timeout", 5*time.Minute, "give up after this long")
	flag.BoolVar(&cfg.verbose, "v", false, "log every session update to stderr")
	flag.BoolVar(&cfg.login, "login", false, "run the agent's terminal login flow interactively, then exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: chat [flags] prompt...\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	cfg.prompt = strings.Join(flag.Args(), " ")
	if cfg.prompt == "" && !cfg.login {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if cfg.login {
		if err := login(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "chat:", err)
			os.Exit(1)
		}
		return
	}
	res, err := run(ctx, cfg, os.Stdout, os.Stderr, os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "chat:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "\n[turn ended: %s]\n", res.stopReason)
}

type result struct {
	protocolVersion acp.ProtocolVersion
	agentInfo       acp.Implementation
	stopReason      acp.StopReason
	reply           string
	sessionID       acp.SessionID
	messageID       acp.MessageID // the inserted user message
	permissions     int           // permission requests answered
	closed          bool          // session/close succeeded
}

func run(ctx context.Context, cfg config, stdout, stderr io.Writer, stdin io.Reader) (*result, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()

	if cfg.cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		cfg.cwd = wd
	}
	cwd, err := filepath.Abs(cfg.cwd)
	if err != nil {
		return nil, err
	}

	args := strings.Fields(cfg.agent)
	if len(args) == 0 {
		return nil, errors.New("empty -agent")
	}
	cl := &client{
		out:     stdout,
		log:     stderr,
		in:      bufio.NewReader(stdin),
		yes:     cfg.yes,
		verbose: cfg.verbose,
		idle:    make(chan acp.StopReason, 1),
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stderr = stderr
	agent, err := acp.StartAgent(cmd, cl)
	if err != nil {
		return nil, err
	}
	defer agent.Close()

	info, err := agent.Initialize(ctx, initializeRequest())
	if err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	}
	if info.ProtocolVersion != acp.CurrentProtocolVersion {
		return nil, fmt.Errorf("agent negotiated protocol version %d; this client speaks only %d", info.ProtocolVersion, acp.CurrentProtocolVersion)
	}
	fmt.Fprintf(stderr, "[connected to %s %s, ACP v%d]\n", info.Info.Name, info.Info.Version, info.ProtocolVersion)

	sess, err := agent.NewSession(ctx, &acp.NewSessionRequest{Cwd: acp.AbsolutePath(cwd)})
	if err != nil {
		var e *acp.Error
		if errors.As(err, &e) && e.Code == acp.ErrorCodeAuthRequired {
			return nil, fmt.Errorf("the agent needs you to log in first (%s); auth methods it offers: %s", e.Message, describeAuth(info.AuthMethods))
		}
		return nil, fmt.Errorf("session/new: %w", err)
	}
	cl.setSession(sess.SessionID)
	cl.mu.Lock()
	cl.prompted = true
	cl.mu.Unlock()

	inserted, err := agent.Prompt(ctx, &acp.PromptRequest{
		SessionID: sess.SessionID,
		Prompt:    []acp.ContentBlock{acp.TextBlock(cfg.prompt)},
	})
	if err != nil {
		return nil, fmt.Errorf("session/prompt: %w", err)
	}

	// In v2 the prompt response only says the message was inserted. The
	// turn ends with an idle state update.
	res := &result{
		protocolVersion: info.ProtocolVersion,
		agentInfo:       info.Info,
		sessionID:       sess.SessionID,
		messageID:       inserted.MessageID,
	}
	select {
	case res.stopReason = <-cl.idle:
	case <-ctx.Done():
		// Ask the agent to stop, and give it a moment to report idle.
		_ = agent.CancelSession(context.Background(), &acp.CancelSessionNotification{SessionID: sess.SessionID})
		select {
		case res.stopReason = <-cl.idle:
		case <-time.After(5 * time.Second):
		}
		return res, ctx.Err()
	case <-agent.Done():
		return res, errors.New("agent closed the connection before the turn ended")
	}
	res.reply = cl.reply()
	cl.mu.Lock()
	turnErr := cl.turnErr
	res.permissions = cl.permissions
	cl.mu.Unlock()

	// Release the session. session/close is optional for agents, so
	// "method not found" is fine.
	if _, err := agent.CloseSession(ctx, &acp.CloseSessionRequest{SessionID: sess.SessionID}); err == nil {
		res.closed = true
	} else if acpErrorCode(err) != acp.ErrorCodeMethodNotFound {
		fmt.Fprintf(stderr, "[session/close failed: %v]\n", err)
	}
	if turnErr != nil {
		if turnErr.Code == acp.ErrorCodeAuthRequired {
			return res, fmt.Errorf("the agent needs you to log in first; auth methods it offers: %s", describeAuth(info.AuthMethods))
		}
		return res, fmt.Errorf("the turn failed: %w", turnErr)
	}
	return res, nil
}

func acpErrorCode(err error) int64 {
	var e *acp.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func initializeRequest() *acp.InitializeRequest {
	return &acp.InitializeRequest{
		ProtocolVersion: acp.CurrentProtocolVersion,
		Info:            acp.Implementation{Name: "acp-go-chat", Version: "0.1.0"},
		// This client can rerun the agent command in a terminal, so the
		// agent may offer terminal login methods (see -login).
		Capabilities: &acp.ClientCapabilities{
			Auth: &acp.ClientAuthCapabilities{Terminal: &acp.TerminalAuthCapabilities{}},
		},
	}
}

// login asks the agent for its terminal login method and runs it: the agent
// command again, with the method's extra arguments and environment, attached
// to this terminal.
func login(ctx context.Context, cfg config) error {
	args := strings.Fields(cfg.agent)
	if len(args) == 0 {
		return errors.New("empty -agent")
	}
	cmd := exec.Command(args[0], args[1:]...)
	agent, err := acp.StartAgent(cmd, &client{log: os.Stderr, out: io.Discard, idle: make(chan acp.StopReason, 1)})
	if err != nil {
		return err
	}
	info, err := agent.Initialize(ctx, initializeRequest())
	agent.Close()
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	for _, m := range info.AuthMethods {
		t, ok := m.Variant.(*acp.AuthMethodTerminal)
		if !ok {
			continue
		}
		fmt.Fprintf(os.Stderr, "[running terminal login %q: %s %s]\n", t.Name, cfg.agent, strings.Join(t.Args, " "))
		lc := exec.CommandContext(ctx, args[0], append(args[1:], t.Args...)...)
		lc.Stdin, lc.Stdout, lc.Stderr = os.Stdin, os.Stdout, os.Stderr
		lc.Env = os.Environ()
		for _, e := range t.Env {
			lc.Env = append(lc.Env, e.Name+"="+e.Value)
		}
		return lc.Run()
	}
	return fmt.Errorf("the agent offers no terminal login; its auth methods: %s", describeAuth(info.AuthMethods))
}

func describeAuth(methods []acp.AuthMethod) string {
	var parts []string
	for _, m := range methods {
		switch v := m.Variant.(type) {
		case *acp.AuthMethodTerminal:
			parts = append(parts, fmt.Sprintf("%s (terminal: %s)", v.Name, v.MethodID))
		case *acp.AuthMethodAgent:
			parts = append(parts, fmt.Sprintf("%s (agent: %s)", v.Name, v.MethodID))
		case *acp.OtherAuthMethod:
			parts = append(parts, string(v.Raw))
		}
	}
	if len(parts) == 0 {
		return "none listed"
	}
	return strings.Join(parts, ", ")
}

// client implements acp.Client for a terminal.
type client struct {
	out, log io.Writer
	in       *bufio.Reader
	yes      bool
	verbose  bool
	idle     chan acp.StopReason

	mu          sync.Mutex
	session     *state.Session
	printed     map[acp.MessageID]bool
	seenRun     bool // a running state was seen, so a later idle ends our turn
	prompted    bool // the prompt was sent
	turnErr     *acp.Error
	permissions int
}

var _ acp.Client = (*client)(nil)

func (c *client) setSession(id acp.SessionID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session = state.New(id)
	c.printed = map[acp.MessageID]bool{}
}

func (c *client) reply() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, e := range c.session.Timeline {
		if m := c.session.Messages[acp.MessageID(e.ID)]; m != nil && m.Role == state.RoleAgent {
			b.WriteString(m.Text())
		}
	}
	return b.String()
}

func (c *client) SessionUpdate(ctx context.Context, n *acp.UpdateSessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil || n.SessionID != c.session.ID {
		return nil // updates before session/new returned, or for another session
	}
	if c.verbose {
		fmt.Fprintf(c.log, "[update %T]\n", n.Update.Variant)
	}
	if err := c.session.Apply(n); err != nil {
		return err
	}
	switch v := n.Update.Variant.(type) {
	case *acp.AgentMessageChunk:
		if t, ok := v.Content.Text(); ok {
			fmt.Fprint(c.out, t)
		}
	case *acp.ToolCallUpdate:
		tc := c.session.ToolCalls[v.ToolCallID]
		title := string(tc.ID)
		if tc.Title != nil {
			title = *tc.Title
		}
		fmt.Fprintf(c.log, "\n[tool %s: %s]\n", tc.Status, title)
	case *acp.StateUpdate:
		switch v.Variant.(type) {
		case *acp.RunningStateUpdate:
			c.seenRun = true
		case *acp.IdleStateUpdate:
			if e := v.Variant.(*acp.IdleStateUpdate).Error; e != nil {
				c.turnErr = e
			}
			// An idle report from before the prompt (a session's initial
			// state) must not end the turn.
			if reason, _ := c.session.Idle(); c.seenRun || (c.prompted && reason != "") {
				select {
				case c.idle <- reason:
				default:
				}
			}
		}
	case *acp.OtherSessionUpdate:
		if c.verbose {
			fmt.Fprintf(c.log, "[unknown update %s: %s]\n", v.SessionUpdate, v.Raw)
		}
	case *acp.Notice:
		fmt.Fprintf(c.log, "\n[%s: %s]\n", v.Severity, v.Title)
	}
	return nil
}

func (c *client) RequestPermission(ctx context.Context, p *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permissions++
	c.mu.Unlock()
	if c.yes {
		for _, o := range p.Options {
			if o.Kind == acp.PermissionOptionKindAllowOnce || o.Kind == acp.PermissionOptionKindAllowAlways {
				fmt.Fprintf(c.log, "\n[permission %q: approved %q]\n", p.Title, o.Name)
				return acp.SelectedOutcome(o.OptionID), nil
			}
		}
	}
	fmt.Fprintf(c.log, "\n[permission] %s\n", p.Title)
	for i, o := range p.Options {
		fmt.Fprintf(c.log, "  %d) %s\n", i+1, o.Name)
	}
	fmt.Fprint(c.log, "choose (empty to dismiss): ")
	line, _ := c.in.ReadString('\n')
	var n int
	if _, err := fmt.Sscan(strings.TrimSpace(line), &n); err == nil && n >= 1 && n <= len(p.Options) {
		return acp.SelectedOutcome(p.Options[n-1].OptionID), nil
	}
	return acp.CancelledOutcome(), nil
}
