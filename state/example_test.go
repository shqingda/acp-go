package state_test

import (
	"encoding/json"
	"fmt"
	"log"

	"github.com/shqingda/acp-go/acp"
	"github.com/shqingda/acp-go/state"
)

// Fold a stream of session/update notifications into a snapshot. A client
// calls Apply from its SessionUpdate handler; here the notifications come
// from JSON, as they would arrive on the wire.
func ExampleSession_Apply() {
	wire := []string{
		`{"sessionId":"s1","update":{"sessionUpdate":"state_update","state":"running"}}`,
		`{"sessionId":"s1","update":{"sessionUpdate":"user_message","messageId":"u1","content":[{"type":"text","text":"Fix the bug"}]}}`,
		`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","title":"Read main.go","kind":"read","status":"in_progress"}}`,
		`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","messageId":"a1","content":{"type":"text","text":"Found "}}}`,
		// A patch: only status changes; the title stays.
		`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed"}}`,
		`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","messageId":"a1","content":{"type":"text","text":"it."}}}`,
		`{"sessionId":"s1","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}}`,
	}

	s := state.New("s1")
	for _, line := range wire {
		var n acp.UpdateSessionNotification
		if err := json.Unmarshal([]byte(line), &n); err != nil {
			log.Fatal(err)
		}
		if err := s.Apply(&n); err != nil {
			log.Fatal(err)
		}
	}

	// Timeline keeps the order in which messages and tool calls appeared.
	for _, e := range s.Timeline {
		switch e.Kind {
		case state.EntryMessage:
			m := s.Messages[acp.MessageID(e.ID)]
			fmt.Printf("%s: %s\n", m.Role, m.Text())
		case state.EntryToolCall:
			tc := s.ToolCalls[acp.ToolCallID(e.ID)]
			fmt.Printf("tool %s (%s): %s\n", *tc.Title, tc.Kind, tc.Status)
		}
	}
	if reason, idle := s.Idle(); idle {
		fmt.Println("idle:", reason)
	}
	// Output:
	// user: Fix the bug
	// tool Read main.go (read): completed
	// agent: Found it.
	// idle: end_turn
}
