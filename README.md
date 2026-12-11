# acp-go

A Go SDK for version 2 of the [Agent Client Protocol](https://agentclientprotocol.com) (ACP),
the JSON-RPC protocol between code editors and AI coding agents.

- **ACP v2 only.** Types are generated from the official schema release
  [`schema-v2.0.0-beta.6`](https://github.com/agentclientprotocol/agent-client-protocol/releases/tag/schema-v2.0.0-beta.6),
  pinned by SHA-256.
- **Both sides.** Write a client that drives agents such as
  [claude-agent-acp](https://github.com/agentclientprotocol/claude-agent-acp) or
  [codex-acp](https://github.com/agentclientprotocol/codex-acp), or write an agent.
- **Patch semantics.** Update fields distinguish *omitted* (unchanged), `null` (cleared) and a value,
  and package `state` folds `session/update` streams into a session snapshot by ID.
- **Forward compatible and tolerant.** Every union keeps unknown variants verbatim, every enum is
  open, and fields the schema marks as tolerant fall back to their default (or drop bad list
  items) instead of failing the whole message.
- **Small.** Standard library only. The JSON-RPC layer is hand-written: newline-delimited
  messages, request/response pairing by ID, ordered notifications, and `context` cancellation.

> ACP v2 is still in beta upstream; this SDK follows its schema releases and is pre-1.0.

## Install

```bash
go get github.com/shqingda/acp-go
```

Go 1.24 or later.

| Package | What it is |
| --- | --- |
| [`acp`](acp) | Protocol types, `ClientConn`, `AgentConn`, `StartAgent` |
| [`state`](state) | Folds `session/update` notifications into a session snapshot |
| [`jsonrpc`](jsonrpc) | The JSON-RPC 2.0 connection underneath, usable on its own |

## Writing a client

Implement `acp.Client`, start the agent, and drive a turn:

```go
type myClient struct{ session *state.Session; idle chan struct{} }

func (c *myClient) SessionUpdate(ctx context.Context, n *acp.UpdateSessionNotification) error {
	c.session.Apply(n)
	switch u := n.Update.Variant.(type) {
	case *acp.AgentMessageChunk:
		if text, ok := u.Content.Text(); ok {
			fmt.Print(text)
		}
	case *acp.StateUpdate:
		if _, idle := c.session.Idle(); idle {
			c.idle <- struct{}{}
		}
	}
	return nil
}

func (c *myClient) RequestPermission(ctx context.Context, p *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
	return acp.SelectedOutcome(p.Options[0].OptionID), nil
}
```

```go
agent, err := acp.StartAgent(exec.Command("npx", "-y", "@agentclientprotocol/claude-agent-acp"), client)
defer agent.Close()

info, err := agent.Initialize(ctx, &acp.InitializeRequest{
	ProtocolVersion: acp.CurrentProtocolVersion, // 2
	Info:            acp.Implementation{Name: "my-editor", Version: "1.0.0"},
})
sess, err := agent.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/abs/project"})
client.session = state.New(sess.SessionID)

_, err = agent.Prompt(ctx, &acp.PromptRequest{
	SessionID: sess.SessionID,
	Prompt:    []acp.ContentBlock{acp.TextBlock("Explain this repo")},
})
<-client.idle // the turn is over
```

In ACP v2, `session/prompt` returns as soon as the agent has *inserted* the message (it returns
its `messageId`). Progress and the end of the turn arrive as `state_update` session updates:
`running`, then `idle` with a `stopReason`. Cancel a turn with `agent.CancelSession(...)`.

`examples/chat` is a complete client.

## Writing an agent

Implement `acp.Agent` (`Initialize`, `NewSession`, `Prompt`, `CancelSession`) plus any optional
methods, and serve stdio:

```go
conn := acp.NewAgentConn(os.Stdin, os.Stdout)
agent := &myAgent{conn: conn} // handlers stream with conn.SessionUpdate(...)
if err := conn.Serve(agent); !errors.Is(err, jsonrpc.ErrClosed) {
	log.Fatal(err)
}
```

Every method beyond the four required ones has its own one-method interface
(`ListSessionsHandler`, `CloseSessionHandler`, `LoginHandler`, ...). The connection detects them
with a type assertion and answers the others with `-32601`. Assert the ones you implement so a
schema change breaks your build instead of silently disabling a method:

```go
var _ acp.CloseSessionHandler = (*myAgent)(nil)
```

Methods whose names start with `_` go to `acp.ExtensionHandler`.
`examples/echoagent` is a complete agent.

## Working with the types

**Unions.** A tagged union such as `ContentBlock` or `SessionUpdate` is a struct with one field,
`Variant`, holding a pointer to a variant type. Use a type switch:

```go
switch v := n.Update.Variant.(type) {
case *acp.AgentMessageChunk:  // ...
case *acp.ToolCallUpdate:     // ...
case *acp.OtherSessionUpdate: // unknown kind; v.SessionUpdate and v.Raw hold it
}
```

**Patches.** Updates that patch a stored entity (`ToolCallUpdate`, `TerminalUpdate`,
`SessionInfoUpdate`, `UsageUpdate`, ...) use `acp.Patch[T]` for optional fields:

```go
u := acp.ToolCallUpdate{
	ToolCallID: "t1",
	Status:     acp.PatchSet(acp.ToolCallStatusCompleted), // replace
	RawOutput:  acp.PatchNull[json.RawMessage](),            // clear
	// Title left unset: unchanged
}
title, ok := u.Title.Get()  // read
u.Kind.ApplyTo(&stored.Kind) // apply to your own state
```

`_meta` patches merge by top-level key: see `acp.Meta.ApplyPatch`.

**State.** `state.Session.Apply` implements the schema's update rules: chunks append to the message,
tool call or terminal with their ID, upserts patch by ID, plans replace or are removed by plan ID,
and `idle`/`running` replace the session state. `Session.Timeline` keeps the order of messages and
tool calls.

## Concurrency model

Each connection reads on one goroutine and dispatches on another, in wire order:

- **Notifications** (`session/update`, `session/cancel`, ...) run one at a time, in order.
- **Requests** each run on their own goroutine, but only after every notification received before
  them has been handled. A `session/request_permission` handler therefore always sees the tool call
  updates that preceded it.
- **Responses** are delivered straight from the read loop, so a handler can call the peer without
  deadlocking.
- **Cancellation**: when a call's `ctx` ends, the SDK sends `$/cancel_request` and returns
  `ctx.Err()`. On the receiving side, `$/cancel_request` cancels the handler's `ctx`; a handler that
  returns the context error is answered with `-32800`.

The dispatch queue is unbounded, so a slow notification handler costs memory but never stalls the
connection.

## Examples

```bash
go run ./examples/chat -agent "go run ./examples/echoagent" "hello there"
go run ./examples/chat -agent "npx -y @agentclientprotocol/claude-agent-acp" "Summarize this repo"
go run ./examples/chat -agent "npx -y @agentclientprotocol/codex-acp" "Summarize this repo"
```

`-yes` approves permission requests automatically and `-v` logs every update.

### Logging in to real agents

Both adapters need credentials. Without them, the turn ends with `-32000 Authentication required`,
and `chat` lists the login methods the agent offers.

- **Claude** (`claude-agent-acp`): set `ANTHROPIC_API_KEY`, or log in once with the agent's
  terminal login, which the example can run for you:

  ```bash
  go run ./examples/chat -login -agent "npx -y @agentclientprotocol/claude-agent-acp"
  ```

- **Codex** (`codex-acp`): set `OPENAI_API_KEY` (the agent's `api-key` method), or sign in with
  ChatGPT via `codex login`.

Both `claude-agent-acp` 0.117.0 and `codex-acp` 2.13.0 negotiate protocol version 2 with this
SDK. Claude streams session updates, including unstable kinds such as `cursor_update`, which
decode as `OtherSessionUpdate`. A full turn against them has not been run, because it needs a
login.

## Tests

```bash
go test -race ./...
```

The suite covers the JSON-RPC layer (pairing, ordering, cancellation, malformed input), the
generated types (every union shape, patches, open enums), the state reducer, an in-process
client/agent run, and the chat example against the echo agent as a subprocess.

**Against Ogma, no login needed.** [Ogma](https://github.com/shqingda/ogma)'s `ogma --acp`
serves ACP v2 and has an offline fixture model (`examples/chat/testdata/ogma-fixture.mjs`). This
test runs a whole session through the chat example (new session, prompt, a `write_file` tool call
that asks for permission, idle, close), then resumes it in a new process with a full replay,
and cancels a turn:

```bash
ACP_E2E_OGMA=~/Projects/ogma/dist/ogma.mjs go test -run Ogma -v ./examples/chat
```

CI does not run this test yet. Ogma's `--acp` v2 endpoint is not on its `main` branch yet, so CI
has nothing to build it from. Building Ogma also needs Node 26.12.1 or later, pnpm 12, a C
compiler for its native helpers, and about 270 MB of dependencies. Once v2 is on Ogma's `main`, a
separate CI job can check it out at a pinned commit, run `pnpm install --frozen-lockfile` and
`node scripts/build.mjs`, and set `ACP_E2E_OGMA`.

**Against any agent**, once you are logged in to it:

```bash
ACP_E2E_AGENT="npx -y @agentclientprotocol/codex-acp" go test -run EndToEnd -v ./examples/chat
```

## The schema and the generator

`schema/` holds the upstream `schema.json` and `meta.json`, and `schema/lock.json` pins their
release tag and SHA-256. `go generate ./...` runs `internal/acpgen`, which refuses to run if a file
does not match its hash, then writes `acp/*_gen.go`. A test fails if the checked-in files are stale.

To move to a newer schema release:

```bash
go run ./internal/acpgen -schema schema -fetch schema-v2.0.0-beta.7
go generate ./...
go test ./...
```

The generator handles the schema's shapes generically and keeps the few judgment calls in tables at
the top of `internal/acpgen/gen.go`. A new shape it does not understand fails generation instead of
producing surprising code.

## Design notes

- **Unions as a wrapper struct plus a sealed interface.** `encoding/json` cannot decode into an
  interface, so each union is a struct whose `UnmarshalJSON` reads the discriminator and decodes the
  right variant. That lets unions sit anywhere: in slices, behind pointers, inside `Patch`. The
  interface's unexported method keeps the variant set closed.
- **Three kinds of optional field.** Required fields are values. Optional fields where omission and
  `null` mean the same are pointers (or nil slices and maps) with `omitempty`. Patch fields are
  `Patch[T]` with `omitzero`, which needs Go 1.24, because `omitempty` never omits a struct.
- **Tolerant decoding where the schema asks for it.** For fields marked
  `x-deserialize-default-on-error` or `x-deserialize-skip-invalid-items`, the generator writes an
  `UnmarshalJSON` that decodes the struct through a method-less alias type, with those fields
  shadowed by `json.RawMessage` (encoding/json fills the shallowest field of a name), then decodes
  each one on its own. A bad value becomes the default (an unset `Patch` for patch fields, never
  a "clear"); a bad list item is dropped. Required fields without a mark stay strict.
- **Open enums as string types.** `type ToolKind string` with constants keeps unknown values
  instead of failing.
- **Small interfaces plus optional ones**, like `http.Flusher`: implementations only write what
  they support.

## Versioning

The SDK has its own semantic version; `acp.SchemaVersion` names the schema release it was generated
from. Until ACP v2 is final, minor versions may change the API when the schema does.

## License

[Apache-2.0](LICENSE)
