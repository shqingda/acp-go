// Package state folds a stream of ACP "session/update" notifications into a
// snapshot of the session: its messages, tool calls, terminals, plans, and
// so on.
//
// ACP v2 describes, for every kind of update, how it changes the session
// (the "x-state" annotations of the schema): chunks append to the message or
// tool call with their ID, upserts patch the entity with their ID (creating
// it if needed), and replacements overwrite. Session.Apply implements those
// rules, so a client can render from the snapshot instead of interpreting
// each update itself.
//
// A Session is not safe for concurrent use. Call Apply from the Client's
// SessionUpdate handler, which the connection runs one notification at a
// time, and guard reads from other goroutines with your own lock.
package state

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/shqingda/acp-go/acp"
)

// Role says who a message belongs to.
type Role string

const (
	RoleUser    Role = "user"
	RoleAgent   Role = "agent"
	RoleThought Role = "thought" // the agent's reasoning
	RoleSession Role = "session" // a message between sessions, such as from a subagent
)

// Message is a user message, an agent message, or a piece of reasoning.
type Message struct {
	ID      acp.MessageID
	Role    Role
	Content []acp.ContentBlock
	Meta    acp.Meta
}

// Text returns the concatenated text blocks of m.
func (m *Message) Text() string {
	var b strings.Builder
	for _, c := range m.Content {
		if t, ok := c.Text(); ok {
			b.WriteString(t)
		}
	}
	return b.String()
}

// ToolCall is the current state of a tool call. A new tool call starts with
// Kind "other" and Status "pending", as the protocol specifies.
type ToolCall struct {
	ID           acp.ToolCallID
	Name         *string
	Title        *string
	Kind         acp.ToolKind
	Status       acp.ToolCallStatus
	Content      []acp.ToolCallContent
	Locations    []acp.ToolCallLocation
	RawInput     json.RawMessage
	RawOutput    json.RawMessage
	Capabilities *acp.ToolCallCapabilities
	Meta         acp.Meta
}

// Terminal is the current state of a terminal the agent displays.
type Terminal struct {
	ID           acp.TerminalID
	Command      *string
	Cwd          *acp.AbsolutePath
	Output       string
	ExitStatus   *acp.TerminalExitStatus
	Size         *acp.TerminalSize
	Capabilities *acp.TerminalCapabilities
	Meta         acp.Meta
}

// Usage is the latest context window and cost report.
type Usage struct {
	Used *uint64
	Size *uint64
	Cost *acp.Cost
	Meta acp.Meta
}

// Compaction is a context compaction and its summary.
type Compaction struct {
	ID      acp.CompactionID
	Status  *acp.CompactionStatus
	Summary []acp.ContentBlock
	Error   *string
	Meta    acp.Meta
}

// EntryKind is the kind of entity an Entry refers to.
type EntryKind string

const (
	EntryMessage  EntryKind = "message"
	EntryToolCall EntryKind = "tool_call"
)

// Entry points at a message or tool call in the timeline.
type Entry struct {
	Kind EntryKind
	ID   string
}

// Session is the snapshot of one ACP session. Its maps are keyed by the IDs
// the agent assigns; Timeline keeps the order in which messages and tool
// calls first appeared.
type Session struct {
	ID        acp.SessionID
	Title     *string
	UpdatedAt *string
	Meta      acp.Meta

	// State is the latest state_update: running, idle (with a stop
	// reason), requires_action, or unknown. Nil until the first one.
	State *acp.StateUpdate

	Messages    map[acp.MessageID]*Message
	ToolCalls   map[acp.ToolCallID]*ToolCall
	Terminals   map[acp.TerminalID]*Terminal
	Plans       map[acp.PlanID]acp.PlanUpdateContent
	Compactions map[acp.CompactionID]*Compaction
	Subagents   map[acp.SessionID]*acp.SubagentUpdate
	Timeline    []Entry

	AvailableCommands []acp.AvailableCommand
	ConfigOptions     []acp.SessionConfigOption
	Usage             Usage
	Notices           []acp.Notice

	// ReplayComplete is set once the agent has finished replaying history
	// after a session/resume.
	ReplayComplete bool

	// Unknown counts updates of kinds this package does not know.
	Unknown int
}

// New returns an empty snapshot of the session with the given ID.
func New(id acp.SessionID) *Session {
	return &Session{
		ID:          id,
		Messages:    map[acp.MessageID]*Message{},
		ToolCalls:   map[acp.ToolCallID]*ToolCall{},
		Terminals:   map[acp.TerminalID]*Terminal{},
		Plans:       map[acp.PlanID]acp.PlanUpdateContent{},
		Compactions: map[acp.CompactionID]*Compaction{},
		Subagents:   map[acp.SessionID]*acp.SubagentUpdate{},
	}
}

// Apply applies a session/update notification. It fails only when the
// notification is for another session.
func (s *Session) Apply(n *acp.UpdateSessionNotification) error {
	if n.SessionID != s.ID {
		return fmt.Errorf("state: update for session %q applied to session %q", n.SessionID, s.ID)
	}
	s.ApplyUpdate(n.Update)
	return nil
}

// ApplyUpdate applies one session update.
func (s *Session) ApplyUpdate(u acp.SessionUpdate) {
	switch v := u.Variant.(type) {
	// Messages: chunks append, whole messages upsert.
	case *acp.UserMessageChunk:
		s.appendChunk(v.MessageID, RoleUser, v.Content)
	case *acp.AgentMessageChunk:
		s.appendChunk(v.MessageID, RoleAgent, v.Content)
	case *acp.AgentThoughtChunk:
		s.appendChunk(v.MessageID, RoleThought, v.Content)
	case *acp.SessionMessageChunk:
		s.appendChunk(v.MessageID, RoleSession, v.Content)
	case *acp.UserMessage:
		s.upsertMessage(v.MessageID, RoleUser, v.Content, v.Meta)
	case *acp.AgentMessage:
		s.upsertMessage(v.MessageID, RoleAgent, v.Content, v.Meta)
	case *acp.AgentThought:
		s.upsertMessage(v.MessageID, RoleThought, v.Content, v.Meta)
	case *acp.SessionMessage:
		s.upsertMessage(v.MessageID, RoleSession, v.Content, v.Meta)

	case *acp.ToolCallUpdate:
		s.upsertToolCall(v)
	case *acp.ToolCallContentChunk:
		tc := s.toolCall(v.ToolCallID)
		tc.Content = append(tc.Content, v.Content)

	case *acp.TerminalUpdate:
		s.upsertTerminal(v)
	case *acp.TerminalOutputChunk:
		s.terminal(v.TerminalID).Output += v.Data

	case *acp.PlanUpdate:
		if id := planID(v.Plan); id != "" {
			s.Plans[id] = v.Plan
		}
	case *acp.PlanRemoved:
		delete(s.Plans, v.PlanID)

	case *acp.StateUpdate:
		st := *v
		s.State = &st
	case *acp.AvailableCommandsUpdate:
		s.AvailableCommands = v.AvailableCommands
	case *acp.ConfigOptionUpdate:
		s.ConfigOptions = v.ConfigOptions
	case *acp.SessionInfoUpdate:
		v.Title.ApplyToPtr(&s.Title)
		v.UpdatedAt.ApplyToPtr(&s.UpdatedAt)
		acp.ApplyMetaPatch(&s.Meta, v.Meta)
	case *acp.UsageUpdate:
		v.Used.ApplyToPtr(&s.Usage.Used)
		v.Size.ApplyToPtr(&s.Usage.Size)
		v.Cost.ApplyToPtr(&s.Usage.Cost)
		acp.ApplyMetaPatch(&s.Usage.Meta, v.Meta)
	case *acp.Notice:
		s.Notices = append(s.Notices, *v)

	case *acp.CompactionUpdate:
		c := s.compaction(v.CompactionID)
		v.Status.ApplyToPtr(&c.Status)
		v.Summary.ApplyTo(&c.Summary)
		v.Error.ApplyToPtr(&c.Error)
		acp.ApplyMetaPatch(&c.Meta, v.Meta)
	case *acp.CompactionSummaryChunk:
		c := s.compaction(v.CompactionID)
		c.Summary = append(c.Summary, v.Content)

	case *acp.SubagentUpdate:
		s.upsertSubagent(v)
	case *acp.ReplayComplete:
		s.ReplayComplete = true
	default:
		s.Unknown++
	}
}

// Idle reports whether the session's latest state is idle and, if so, the
// stop reason ("" when the agent gave none).
func (s *Session) Idle() (acp.StopReason, bool) {
	if s.State == nil {
		return "", false
	}
	idle, ok := s.State.Variant.(*acp.IdleStateUpdate)
	if !ok {
		return "", false
	}
	if idle.StopReason == nil {
		return "", true
	}
	return *idle.StopReason, true
}

func (s *Session) message(id acp.MessageID, role Role) *Message {
	m := s.Messages[id]
	if m == nil {
		m = &Message{ID: id, Role: role}
		s.Messages[id] = m
		s.Timeline = append(s.Timeline, Entry{Kind: EntryMessage, ID: string(id)})
	}
	return m
}

func (s *Session) appendChunk(id acp.MessageID, role Role, c acp.ContentBlock) {
	m := s.message(id, role)
	m.Content = append(m.Content, c)
}

func (s *Session) upsertMessage(id acp.MessageID, role Role, content acp.Patch[[]acp.ContentBlock], meta acp.Patch[acp.Meta]) {
	m := s.message(id, role)
	content.ApplyTo(&m.Content)
	acp.ApplyMetaPatch(&m.Meta, meta)
}

func (s *Session) toolCall(id acp.ToolCallID) *ToolCall {
	tc := s.ToolCalls[id]
	if tc == nil {
		tc = &ToolCall{ID: id, Kind: acp.ToolKindOther, Status: acp.ToolCallStatusPending}
		s.ToolCalls[id] = tc
		s.Timeline = append(s.Timeline, Entry{Kind: EntryToolCall, ID: string(id)})
	}
	return tc
}

func (s *Session) upsertToolCall(u *acp.ToolCallUpdate) {
	tc := s.toolCall(u.ToolCallID)
	u.Name.ApplyToPtr(&tc.Name)
	u.Title.ApplyToPtr(&tc.Title)
	// null resets kind and status to their defaults rather than to "".
	if u.Kind.IsNull() {
		tc.Kind = acp.ToolKindOther
	} else {
		u.Kind.ApplyTo(&tc.Kind)
	}
	if u.Status.IsNull() {
		tc.Status = acp.ToolCallStatusPending
	} else {
		u.Status.ApplyTo(&tc.Status)
	}
	u.Content.ApplyTo(&tc.Content)
	u.Locations.ApplyTo(&tc.Locations)
	applyRaw(&tc.RawInput, u.RawInput)
	applyRaw(&tc.RawOutput, u.RawOutput)
	u.Capabilities.ApplyToPtr(&tc.Capabilities)
	acp.ApplyMetaPatch(&tc.Meta, u.Meta)
}

// applyRaw stores a raw JSON patch, treating a set value of JSON null as a
// clear.
func applyRaw(dst *json.RawMessage, p acp.Patch[json.RawMessage]) {
	p.ApplyTo(dst)
	if string(*dst) == "null" {
		*dst = nil
	}
}

func (s *Session) terminal(id acp.TerminalID) *Terminal {
	t := s.Terminals[id]
	if t == nil {
		t = &Terminal{ID: id}
		s.Terminals[id] = t
	}
	return t
}

func (s *Session) upsertTerminal(u *acp.TerminalUpdate) {
	t := s.terminal(u.TerminalID)
	u.Command.ApplyToPtr(&t.Command)
	u.Cwd.ApplyToPtr(&t.Cwd)
	if u.Output.IsNull() {
		t.Output = ""
	} else if o, ok := u.Output.Get(); ok {
		t.Output = o.Data
	}
	u.ExitStatus.ApplyToPtr(&t.ExitStatus)
	u.Size.ApplyToPtr(&t.Size)
	u.Capabilities.ApplyToPtr(&t.Capabilities)
	acp.ApplyMetaPatch(&t.Meta, u.Meta)
}

func (s *Session) compaction(id acp.CompactionID) *Compaction {
	c := s.Compactions[id]
	if c == nil {
		c = &Compaction{ID: id}
		s.Compactions[id] = c
	}
	return c
}

func (s *Session) upsertSubagent(u *acp.SubagentUpdate) {
	cur := s.Subagents[u.SessionID]
	if cur == nil {
		cp := *u
		s.Subagents[u.SessionID] = &cp
		return
	}
	// A field the update leaves unset keeps the stored state; null or a
	// value replaces it.
	if !u.Title.IsUnset() {
		cur.Title = u.Title
	}
	if !u.Description.IsUnset() {
		cur.Description = u.Description
	}
	if !u.Capabilities.IsUnset() {
		cur.Capabilities = u.Capabilities
	}
	if !u.State.IsUnset() {
		cur.State = u.State
	}
	if !u.Cwd.IsUnset() {
		cur.Cwd = u.Cwd
	}
	if !u.AdditionalDirectories.IsUnset() {
		cur.AdditionalDirectories = u.AdditionalDirectories
	}
	if !u.Meta.IsUnset() {
		var m acp.Meta
		if v, ok := cur.Meta.Get(); ok {
			m = v
		}
		acp.ApplyMetaPatch(&m, u.Meta)
		if m == nil {
			cur.Meta = acp.PatchNull[acp.Meta]()
		} else {
			cur.Meta = acp.PatchSet(m)
		}
	}
}

func planID(p acp.PlanUpdateContent) acp.PlanID {
	switch v := p.Variant.(type) {
	case *acp.PlanItems:
		return v.PlanID
	case *acp.PlanMarkdown:
		return v.PlanID
	case *acp.OtherPlanUpdateContent:
		var probe struct {
			PlanID acp.PlanID `json:"planId"`
		}
		_ = json.Unmarshal(v.Raw, &probe)
		return probe.PlanID
	}
	return ""
}
