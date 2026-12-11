package acp

import (
	"encoding/json"
	"testing"
)

// These tests send malformed values in fields the schema marks as tolerant
// (x-deserialize-default-on-error, x-deserialize-skip-invalid-items) and
// check that the message still decodes, with the bad part defaulted or
// dropped.

func TestDefaultOnErrorKeepsTheMessage(t *testing.T) {
	// capabilities is default-on-error: a malformed one must not make the
	// whole initialize request fail.
	var req InitializeRequest
	in := `{"protocolVersion":2,"info":{"name":"x","version":"1"},"capabilities":"oops"}`
	if err := json.Unmarshal([]byte(in), &req); err != nil {
		t.Fatalf("initialize with bad capabilities: %v", err)
	}
	if req.Capabilities != nil {
		t.Fatalf("bad capabilities should default to nil, got %+v", req.Capabilities)
	}
	if req.ProtocolVersion != 2 || req.Info.Name != "x" {
		t.Fatalf("the other fields must still decode: %+v", req)
	}

	// _meta of the wrong type defaults too.
	var tc TextContent
	if err := json.Unmarshal([]byte(`{"text":"hi","_meta":[1,2]}`), &tc); err != nil {
		t.Fatal(err)
	}
	if tc.Text != "hi" || tc.Meta != nil {
		t.Fatalf("got %+v", tc)
	}
}

func TestRequiredFieldsStayStrict(t *testing.T) {
	// protocolVersion has no tolerance mark: a bad one is still an error.
	var req InitializeRequest
	if err := json.Unmarshal([]byte(`{"protocolVersion":"two","info":{"name":"x","version":"1"}}`), &req); err == nil {
		t.Fatal("a bad protocolVersion must fail")
	}
}

func TestPatchFieldDefaultsToUnset(t *testing.T) {
	// A malformed patch value must not be read as "clear": it defaults to
	// unset, which leaves the stored value alone.
	var u ToolCallUpdate
	in := `{"toolCallId":"t","title":{"not":"a string"},"status":"completed","kind":null}`
	if err := json.Unmarshal([]byte(in), &u); err != nil {
		t.Fatal(err)
	}
	if !u.Title.IsUnset() {
		t.Fatalf("bad title should be unset, got null=%v set=%v", u.Title.IsNull(), u.Title.IsSet())
	}
	if s, _ := u.Status.Get(); s != ToolCallStatusCompleted {
		t.Fatal("status should still decode")
	}
	if !u.Kind.IsNull() {
		t.Fatal("an explicit null must stay null")
	}
}

func TestSkipInvalidItems(t *testing.T) {
	// One bad entry in a plan must not lose the others.
	var p PlanItems
	in := `{"planId":"p","entries":[{"content":"a","priority":"high","status":"pending"},42,{"content":"b","priority":"low","status":"completed"}]}`
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 2 || p.Entries[0].Content != "a" || p.Entries[1].Content != "b" {
		t.Fatalf("got %+v", p.Entries)
	}

	// A list that is not an array at all fails when the field has no
	// default-on-error mark...
	if err := json.Unmarshal([]byte(`{"planId":"p","entries":"nope"}`), &p); err == nil {
		t.Fatal("entries that are not an array must fail")
	}
	// ...and defaults when it has one.
	var r ListSessionsResponse
	if err := json.Unmarshal([]byte(`{"sessions":"nope"}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Sessions != nil {
		t.Fatalf("got %+v", r.Sessions)
	}
}

func TestSkipInvalidItemsInPatch(t *testing.T) {
	var u ToolCallUpdate
	in := `{"toolCallId":"t","content":[{"type":"content","content":{"type":"text","text":"ok"}},"junk",{"type":"diff","changes":7}]}`
	if err := json.Unmarshal([]byte(in), &u); err != nil {
		t.Fatal(err)
	}
	c, ok := u.Content.Get()
	if !ok || len(c) != 1 {
		t.Fatalf("want the one valid item, got %d (set=%v)", len(c), ok)
	}

	// An empty array is still a set Patch (it clears the collection), not
	// an unset one.
	var empty ToolCallUpdate
	if err := json.Unmarshal([]byte(`{"toolCallId":"t","content":[]}`), &empty); err != nil {
		t.Fatal(err)
	}
	if !empty.Content.IsSet() {
		t.Fatal("[] must be a set Patch")
	}
}

func TestTolerantDecodingThroughUnions(t *testing.T) {
	// The chunk variants are defined types of ContentChunk; they must keep
	// its tolerant decoding.
	var u SessionUpdate
	in := `{"sessionUpdate":"agent_message_chunk","messageId":"m","content":{"type":"text","text":"hi","annotations":"bad"},"_meta":5}`
	if err := json.Unmarshal([]byte(in), &u); err != nil {
		t.Fatal(err)
	}
	chunk := u.Variant.(*AgentMessageChunk)
	text := chunk.Content.Variant.(*TextContent)
	if text.Text != "hi" || text.Annotations != nil || chunk.Meta != nil {
		t.Fatalf("got %+v / %+v", chunk, text)
	}
}

func TestTolerantDecodingRoundTrip(t *testing.T) {
	// Custom decoding must not change what valid input decodes to.
	roundTrip(t, `{"toolCallId":"t","title":"x","content":[],"locations":null,"_meta":{"a":1}}`, func(u *ToolCallUpdate) {
		if !u.Locations.IsNull() || !u.Content.IsSet() {
			t.Fatalf("got %+v", u)
		}
	})
}
