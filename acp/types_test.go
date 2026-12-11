package acp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// roundTrip decodes in into a T, checks it with check, encodes it again and
// compares the JSON semantically with in.
func roundTrip[T any](t *testing.T, in string, check func(*T)) {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatalf("decode %s: %v", in, err)
	}
	if check != nil {
		check(&v)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	assertJSONEqual(t, in, string(out))
}

func assertJSONEqual(t *testing.T, want, got string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(want), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(got), &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("JSON differs\nwant %s\ngot  %s", want, got)
	}
}

func TestContentBlockVariants(t *testing.T) {
	roundTrip(t, `{"type":"text","text":"hi","annotations":{"priority":0.5}}`, func(b *ContentBlock) {
		v, ok := b.Variant.(*TextContent)
		if !ok || v.Text != "hi" || v.Annotations == nil {
			t.Fatalf("got %#v", b.Variant)
		}
	})
	roundTrip(t, `{"type":"image","data":"AAA=","mimeType":"image/png"}`, func(b *ContentBlock) {
		if v, ok := b.Variant.(*ImageContent); !ok || v.MIMEType != "image/png" {
			t.Fatalf("got %#v", b.Variant)
		}
	})
	roundTrip(t, `{"type":"resource","resource":{"uri":"file:///a","text":"x"}}`, func(b *ContentBlock) {
		v := b.Variant.(*EmbeddedResource)
		if _, ok := v.Resource.Variant.(*TextResourceContents); !ok {
			t.Fatalf("got %#v", v.Resource.Variant)
		}
	})
	roundTrip(t, `{"type":"resource","resource":{"uri":"file:///a","blob":"AA=="}}`, func(b *ContentBlock) {
		v := b.Variant.(*EmbeddedResource)
		if _, ok := v.Resource.Variant.(*BlobResourceContents); !ok {
			t.Fatalf("got %#v", v.Resource.Variant)
		}
	})
}

func TestUnknownVariantRoundTrips(t *testing.T) {
	in := `{"type":"hologram","depth":3,"nested":{"a":[1,2]}}`
	roundTrip(t, in, func(b *ContentBlock) {
		v, ok := b.Variant.(*OtherContentBlock)
		if !ok || v.Type != "hologram" {
			t.Fatalf("got %#v", b.Variant)
		}
	})
	// A future session update must not break decoding of the notification.
	roundTrip(t, `{"sessionId":"s","update":{"sessionUpdate":"telepathy","x":1}}`, func(n *UpdateSessionNotification) {
		if v, ok := n.Update.Variant.(*OtherSessionUpdate); !ok || v.SessionUpdate != "telepathy" {
			t.Fatalf("got %#v", n.Update.Variant)
		}
	})
}

func TestUnionMarshalAddsDiscriminator(t *testing.T) {
	b, err := json.Marshal(TextBlock("hello"))
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, `{"type":"text","text":"hello"}`, string(b))
	if !strings.HasPrefix(string(b), `{"type":"text"`) {
		t.Fatalf("discriminator should come first: %s", b)
	}

	// An empty variant still gets its discriminator.
	b, err = json.Marshal(CancelledOutcome())
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, `{"outcome":{"outcome":"cancelled"}}`, string(b))

	if _, err := json.Marshal(ContentBlock{}); err == nil {
		t.Fatal("a union without a variant must not encode")
	}
}

func TestSessionUpdateChunksAreDistinctTypes(t *testing.T) {
	for tag, want := range map[string]any{
		"user_message_chunk":  &UserMessageChunk{},
		"agent_message_chunk": &AgentMessageChunk{},
		"agent_thought_chunk": &AgentThoughtChunk{},
	} {
		in := `{"sessionUpdate":"` + tag + `","messageId":"m1","content":{"type":"text","text":"x"}}`
		roundTrip(t, in, func(u *SessionUpdate) {
			if reflect.TypeOf(u.Variant) != reflect.TypeOf(want) {
				t.Fatalf("%s decoded as %T", tag, u.Variant)
			}
		})
	}
}

func TestStateUpdateIdle(t *testing.T) {
	roundTrip(t, `{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}`, func(u *SessionUpdate) {
		idle, ok := u.Variant.(*StateUpdate)
		if !ok {
			t.Fatalf("got %T", u.Variant)
		}
		v, ok := idle.Variant.(*IdleStateUpdate)
		if !ok || v.StopReason == nil || *v.StopReason != StopReasonEndTurn {
			t.Fatalf("got %#v", idle.Variant)
		}
	})
	roundTrip(t, `{"state":"idle","stopReason":"error","error":{"code":-32603,"message":"boom"}}`, func(u *StateUpdate) {
		v := u.Variant.(*IdleStateUpdate)
		if v.Error == nil || v.Error.Code != -32603 {
			t.Fatalf("got %#v", v)
		}
	})
	// A future stop reason is kept as is.
	roundTrip(t, `{"state":"idle","stopReason":"gave_up"}`, func(u *StateUpdate) {
		if v := u.Variant.(*IdleStateUpdate); *v.StopReason != "gave_up" {
			t.Fatalf("got %v", *v.StopReason)
		}
	})
}

func TestToolCallUpdatePatchStates(t *testing.T) {
	in := `{"toolCallId":"t1","title":null,"kind":"edit","content":[{"type":"content","content":{"type":"text","text":"x"}}]}`
	roundTrip(t, in, func(u *ToolCallUpdate) {
		if !u.Title.IsNull() {
			t.Error("title should be null")
		}
		if k, ok := u.Kind.Get(); !ok || k != ToolKindEdit {
			t.Error("kind should be set to edit")
		}
		if !u.Status.IsUnset() || !u.Name.IsUnset() || !u.RawInput.IsUnset() {
			t.Error("absent members should be unset")
		}
		c, ok := u.Content.Get()
		if !ok || len(c) != 1 {
			t.Fatal("content should hold one item")
		}
		if _, ok := c[0].Variant.(*Content); !ok {
			t.Errorf("content item is %T", c[0].Variant)
		}
	})

	// Encoding leaves unset members out entirely.
	b, err := json.Marshal(ToolCallUpdate{ToolCallID: "t2", Status: PatchSet(ToolCallStatusCompleted), RawOutput: PatchNull[json.RawMessage]()})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, `{"toolCallId":"t2","status":"completed","rawOutput":null}`, string(b))
}

func TestPatchApply(t *testing.T) {
	title := "old"
	PatchSet("new").ApplyTo(&title)
	if title != "new" {
		t.Fatal(title)
	}
	Patch[string]{}.ApplyTo(&title)
	if title != "new" {
		t.Fatal("unset must not change the value")
	}
	PatchNull[string]().ApplyTo(&title)
	if title != "" {
		t.Fatal("null must clear the value")
	}
	p := Ptr(3)
	PatchNull[int]().ApplyToPtr(&p)
	if p != nil {
		t.Fatal("null must clear the pointer")
	}
	PatchSet(4).ApplyToPtr(&p)
	if p == nil || *p != 4 {
		t.Fatal("set must store the value")
	}
}

func TestMetaPatch(t *testing.T) {
	stored := Meta{"a": 1.0, "b": map[string]any{"x": 1.0}, "c": "keep"}
	var patch Meta
	if err := json.Unmarshal([]byte(`{"a":2,"b":{"y":2},"d":null,"c":null}`), &patch); err != nil {
		t.Fatal(err)
	}
	got := stored.ApplyPatch(patch)
	want := Meta{"a": 2.0, "b": map[string]any{"y": 2.0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if stored["c"] != "keep" {
		t.Fatal("ApplyPatch must not modify its receiver")
	}

	m := Meta{"a": 1.0}
	ApplyMetaPatch(&m, PatchNull[Meta]())
	if m != nil {
		t.Fatal("null must clear the metadata")
	}
}

func TestFlattenedTypes(t *testing.T) {
	roundTrip(t, `{"sessionId":"s","configId":"model","type":"id","value":"opus"}`, func(r *SetSessionConfigOptionRequest) {
		if r.Type != SessionConfigValueTypeID || string(r.Value) != `"opus"` {
			t.Fatalf("got %#v", r)
		}
	})
	b, _ := json.Marshal(SetConfigOptionBool("s", "thinking", true))
	assertJSONEqual(t, `{"sessionId":"s","configId":"thinking","type":"boolean","value":true}`, string(b))

	roundTrip(t, `{"action":"accept","content":{"name":"x","n":3}}`, func(r *CreateElicitationResponse) {
		if r.Action != ElicitationActionAccept || r.Content["name"] != "x" {
			t.Fatalf("got %#v", r)
		}
	})
	roundTrip(t, `{"mode":"form","sessionId":"s","message":"m","requestedSchema":{"type":"object","properties":{}}}`, func(r *CreateElicitationRequest) {
		v, ok := r.Variant.(*ElicitationFormMode)
		if !ok || v.SessionID == nil || *v.SessionID != "s" {
			t.Fatalf("got %#v", r.Variant)
		}
	})
	roundTrip(t, `{"mode":"url","requestId":7,"message":"m","elicitationId":"e","url":"https://x"}`, func(r *CreateElicitationRequest) {
		v := r.Variant.(*ElicitationURLMode)
		if n, ok := v.RequestID.Int64(); !ok || n != 7 {
			t.Fatalf("got %#v", v.RequestID)
		}
	})
}

func TestMergedVariantUnions(t *testing.T) {
	roundTrip(t, `{"type":"select","configId":"model","name":"Model","currentValue":"a","options":[{"value":"a","name":"A"}]}`, func(o *SessionConfigOption) {
		v, ok := o.Variant.(*SessionConfigSelect)
		if !ok || v.ConfigID != "model" || v.CurrentValue != "a" || len(v.Options.Options) != 1 {
			t.Fatalf("got %#v", o.Variant)
		}
	})
	roundTrip(t, `{"type":"select","configId":"m","name":"M","currentValue":"a","options":[{"groupId":"g","name":"G","options":[{"value":"a","name":"A"}]}]}`, func(o *SessionConfigOption) {
		v := o.Variant.(*SessionConfigSelect)
		if len(v.Options.Groups) != 1 || v.Options.Options != nil {
			t.Fatalf("got %#v", v.Options)
		}
	})
	roundTrip(t, `{"type":"boolean","configId":"t","name":"T","currentValue":true}`, func(o *SessionConfigOption) {
		if v, ok := o.Variant.(*SessionConfigBoolean); !ok || !v.CurrentValue {
			t.Fatalf("got %#v", o.Variant)
		}
	})
	roundTrip(t, `{"operation":"move","oldPath":"/a","path":"/b","fileType":"text"}`, func(c *DiffChange) {
		v, ok := c.Variant.(*DiffChangeMove)
		if !ok || v.OldPath != "/a" || v.Path != "/b" {
			t.Fatalf("got %#v", c.Variant)
		}
	})
}

func TestOpenEnumKeepsUnknownValue(t *testing.T) {
	var k ToolKind
	if err := json.Unmarshal([]byte(`"teleport"`), &k); err != nil {
		t.Fatal(err)
	}
	if k != "teleport" {
		t.Fatal(k)
	}
}

func TestOmittedOptionalFields(t *testing.T) {
	b, err := json.Marshal(NewSessionRequest{Cwd: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, `{"cwd":"/w"}`, string(b))
}

func TestErrorConstructors(t *testing.T) {
	e := NewSessionNotFound("s1")
	if e.Code != ErrorCodeResourceNotFound || string(e.Data) != `{"sessionId":"s1"}` {
		t.Fatalf("got %v", e)
	}
	e = NewUnsupportedProtocolVersion(3, 2)
	if e.Code != ErrorCodeUnsupportedProtocolVersion || string(e.Data) != `{"requested":3,"supported":[2]}` {
		t.Fatalf("got %v", e)
	}
}
