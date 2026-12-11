package acp

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// AgentProcess is a ClientConn to an agent running as a subprocess, over
// its stdin and stdout. It embeds *ClientConn, so all the client methods
// (Initialize, Prompt, ...) are available on it directly.
type AgentProcess struct {
	*ClientConn
	Cmd *exec.Cmd

	exited  chan struct{}
	waitErr error
}

// StartAgent starts cmd and connects client to it over the command's stdin
// and stdout. cmd must not have Stdin or Stdout set. If cmd.Stderr is nil,
// the agent's stderr goes to this process's stderr, so that its logs stay
// visible.
//
// Use exec.CommandContext for a command that should be killed when a context
// ends.
func StartAgent(cmd *exec.Cmd, client Client, opts ...Option) (*AgentProcess, error) {
	if cmd.Stdin != nil || cmd.Stdout != nil {
		return nil, errors.New("acp: StartAgent needs a command without Stdin or Stdout")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("acp: starting agent: %w", err)
	}
	p := &AgentProcess{
		ClientConn: NewClientConn(stdout, stdin, client, opts...),
		Cmd:        cmd,
		exited:     make(chan struct{}),
	}
	go func() {
		// Wait for the connection to see EOF before reaping the process:
		// cmd.Wait closes the stdout pipe, which could cut off the last
		// messages.
		<-p.ClientConn.Done()
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// Exited is closed once the agent process has exited.
func (p *AgentProcess) Exited() <-chan struct{} { return p.exited }

// Close closes the agent's stdin, which tells a well-behaved agent to exit,
// and waits up to five seconds for it to do so before killing it. It
// returns the process's exit error, if any.
func (p *AgentProcess) Close() error {
	return p.CloseTimeout(5 * time.Second)
}

// CloseTimeout is Close with a custom grace period.
func (p *AgentProcess) CloseTimeout(grace time.Duration) error {
	closeErr := p.ClientConn.Close()
	select {
	case <-p.exited:
	case <-time.After(grace):
		_ = p.Cmd.Process.Kill()
		<-p.exited
	}
	var exitErr *exec.ExitError
	if p.waitErr != nil && !errors.As(p.waitErr, &exitErr) {
		return p.waitErr
	}
	if closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
		return closeErr
	}
	return p.waitErr
}
