package state

import (
	"encoding/json"
	"testing"

	"github.com/shqingda/acp-go/acp"
)

// apply decodes each update from JSON, the way it arrives on the wire, and
// applies it.
func apply(t *testing.T, s *Session, updates ...string) {
	t.Helper()
	for _, u := range updates {
		var n acp.UpdateSessionNotification
		if err := json.Unmarshal([]byte(`{"sessionId":"s1","update":`+u+`}`), &n); err != nil {
			t.Fatalf("decode %s: %v", u, err)
		}
		if err := s.Apply(&n); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMessageChunksAppendByID(t *testing.T) {
	s := New("s1")
	apply(t, s,
		`{"sessionUpdate":"agent_message_chunk","messageId":"a","content":{"type":"text","text":"Hel"}}`,
		`{"sessionUpdate":"agent_thought_chunk","messageId":"b","content":{"type":"text","text":"hmm"}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"a","content":{"type":"text","text":"lo"}}`,
	)
	if got := s.Messages["a"].Text(); got != "Hello" {
		t.Fatalf("got %q", got)
	}
	if s.Messages["b"].Role != RoleThought {
		t.Fatal("thought role")
	}
	if len(s.Timeline) != 2 || s.Timeline[0].ID != "a" || s.Timeline[1].ID != "b" {
		t.Fatalf("timeline %v", s.Timeline)
	}
}

func TestMessageUpsertReplacesOrClearsContent(t *testing.T) {
	s := New("s1")
	apply(t, s,
		`{"sessionUpdate":"user_message_chunk","messageId":"u","content":{"type":"text","text":"draft"}}`,
		`{"sessionUpdate":"user_message","messageId":"u","content":[{"type":"text","text":"final"}]}`,
	)
	if got := s.Messages["u"].Text(); got != "final" {
		t.Fatalf("got %q", got)
	}
	apply(t, s, `{"sessionUpdate":"user_message","messageId":"u"}`)
	if got := s.Messages["u"].Text(); got != "final" {
		t.Fatal("an omitted content must leave the message unchanged")
	}
	apply(t, s, `{"sessionUpdate":"user_message","messageId":"u","content":null}`)
	if len(s.Messages["u"].Content) != 0 {
		t.Fatal("null content must clear the message")
	}
}

func TestToolCallPatchSemantics(t *testing.T) {
	s := New("s1")
	apply(t, s, `{"sessionUpdate":"tool_call_update","toolCallId":"t","title":"Read file","kind":"read"}`)
	tc := s.ToolCalls["t"]
	if tc.Status != acp.ToolCallStatusPending {
		t.Fatalf("new tool call status %q, want pending", tc.Status)
	}
	if tc.Title == nil || *tc.Title != "Read file" || tc.Kind != acp.ToolKindRead {
		t.Fatalf("got %+v", tc)
	}

	apply(t, s,
		`{"sessionUpdate":"tool_call_update","toolCallId":"t","status":"in_progress","rawInput":{"path":"/a"}}`,
		`{"sessionUpdate":"tool_call_content_chunk","toolCallId":"t","content":{"type":"content","content":{"type":"text","text":"x"}}}`,
	)
	if tc.Status != acp.ToolCallStatusInProgress || string(tc.RawInput) != `{"path":"/a"}` {
		t.Fatalf("got %+v", tc)
	}
	if tc.Title == nil {
		t.Fatal("an omitted title must stay")
	}
	if len(tc.Content) != 1 {
		t.Fatal("content chunk must append")
	}

	apply(t, s, `{"sessionUpdate":"tool_call_update","toolCallId":"t","title":null,"kind":null,"rawInput":null,"content":[],"_meta":{"k":1}}`)
	if tc.Title != nil || tc.Kind != acp.ToolKindOther || tc.RawInput != nil || len(tc.Content) != 0 {
		t.Fatalf("null must clear: %+v", tc)
	}
	apply(t, s, `{"sessionUpdate":"tool_call_update","toolCallId":"t","_meta":{"j":2,"k":null}}`)
	if len(tc.Meta) != 1 || tc.Meta["j"] != 2.0 {
		t.Fatalf("meta patch: %v", tc.Meta)
	}
}

func TestTerminal(t *testing.T) {
	s := New("s1")
	apply(t, s,
		`{"sessionUpdate":"terminal_update","terminalId":"x","command":"ls"}`,
		`{"sessionUpdate":"terminal_output_chunk","terminalId":"x","data":"a\n"}`,
		`{"sessionUpdate":"terminal_output_chunk","terminalId":"x","data":"b\n"}`,
		`{"sessionUpdate":"terminal_update","terminalId":"x","exitStatus":{"exitCode":0}}`,
	)
	term := s.Terminals["x"]
	if term.Output != "a\nb\n" || *term.Command != "ls" || *term.ExitStatus.ExitCode != 0 {
		t.Fatalf("got %+v", term)
	}
	apply(t, s, `{"sessionUpdate":"terminal_update","terminalId":"x","output":{"data":"reset"}}`)
	if term.Output != "reset" {
		t.Fatal("output replaces")
	}
}

func TestPlansReplaceAndRemove(t *testing.T) {
	s := New("s1")
	apply(t, s,
		`{"sessionUpdate":"plan_update","plan":{"type":"items","planId":"p","entries":[]}}`,
		`{"sessionUpdate":"plan_update","plan":{"type":"markdown","planId":"p","content":"# x"}}`,
	)
	if _, ok := s.Plans["p"].Variant.(*acp.PlanMarkdown); !ok {
		t.Fatal("plan should be replaced by the markdown one")
	}
	apply(t, s, `{"sessionUpdate":"plan_removed","planId":"p"}`)
	if len(s.Plans) != 0 {
		t.Fatal("plan should be removed")
	}
}

func TestSessionInfoUsageAndState(t *testing.T) {
	s := New("s1")
	apply(t, s,
		`{"sessionUpdate":"session_info_update","title":"T"}`,
		`{"sessionUpdate":"usage_update","used":10,"size":100,"cost":{"amount":0.5,"currency":"USD"}}`,
		`{"sessionUpdate":"usage_update","used":20}`,
		`{"sessionUpdate":"state_update","state":"running"}`,
	)
	if *s.Title != "T" || *s.Usage.Used != 20 || *s.Usage.Size != 100 || s.Usage.Cost.Amount != 0.5 {
		t.Fatalf("got %+v %+v", s.Title, s.Usage)
	}
	if _, idle := s.Idle(); idle {
		t.Fatal("running is not idle")
	}
	apply(t, s,
		`{"sessionUpdate":"session_info_update","title":null}`,
		`{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}`,
	)
	if s.Title != nil {
		t.Fatal("title should be cleared")
	}
	if r, idle := s.Idle(); !idle || r != acp.StopReasonEndTurn {
		t.Fatalf("idle %v %v", r, idle)
	}
}

func TestUnknownUpdatesAreCounted(t *testing.T) {
	s := New("s1")
	apply(t, s, `{"sessionUpdate":"from_the_future","x":1}`)
	if s.Unknown != 1 {
		t.Fatal(s.Unknown)
	}
}

func TestWrongSessionIsRejected(t *testing.T) {
	s := New("other")
	n := &acp.UpdateSessionNotification{SessionID: "s1"}
	if err := s.Apply(n); err == nil {
		t.Fatal("expected an error")
	}
}
