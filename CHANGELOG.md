# Changelog

All notable changes to this project are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). Before 1.0, a minor version may break the API.

## [Unreleased]

## [0.1.0]

The first release: a Go SDK for version 2 of the Agent Client Protocol.

ACP schema: [`schema-v2.0.0-beta.6`](https://github.com/agentclientprotocol/agent-client-protocol/releases/tag/schema-v2.0.0-beta.6)
(`acp.SchemaVersion = "2.0.0-beta.6"`, protocol version 2). The schema files are pinned by
SHA-256 in `schema/lock.json`. Requires Go 1.24.

### Added

- `acp`: protocol types generated from the schema, with the schema's descriptions as doc
  comments.
  - Tagged unions are a wrapper struct with a sealed `Variant` interface. Each union has an
    `Other*` variant that keeps unknown variants verbatim.
  - String enums are open: unknown values are kept.
  - `Patch[T]` gives patch fields three states: unset, null and set.
  - Tolerant decoding follows `x-deserialize-default-on-error` and
    `x-deserialize-skip-invalid-items`.
- `acp`: client and agent connections.
  - `ClientConn` and `StartAgent` (agent subprocess over stdio).
  - `AgentConn` with `Serve`.
  - Small required `Client`/`Agent` interfaces, plus one optional `<Method>Handler` interface for
    each other method.
  - Extension methods (`_`-prefixed) through `ExtensionHandler`.
- `jsonrpc`: JSON-RPC 2.0 over newline-delimited streams.
  - Requests and responses are paired by ID; IDs are strings or integers only.
  - Notification handlers run in order. A request handler starts only after the notifications
    that came before it are handled.
  - Cancellation with `context` and `$/cancel_request`; a cancelled request is answered with
    `-32800`.
  - Batches are rejected.
- `state`: folds `session/update` notifications into a session snapshot (messages, tool calls,
  terminals, plans, usage and more), following the schema's `x-state` rules.
- `internal/acpgen`: the generator.
  - `go generate ./acp` regenerates the code.
  - `-fetch <tag>` downloads a schema release and updates the lock.
- Examples:
  - `examples/echoagent`: a minimal agent.
  - `examples/chat`: a one-turn client. It can run an agent's terminal login (`-login`) and closes
    the session at the end.
  - Runnable godoc examples: `ExampleStartAgent`, `ExampleNewAgentConn` and
    `ExampleSession_Apply`.
- Tests:
  - Unit tests for every package.
  - An in-process client/agent test.
  - A chat example test against the echo agent.
  - An opt-in end-to-end test against Ogma's `ogma --acp` with its offline fixture model
    (`ACP_E2E_OGMA`). It covers new session, prompt, a tool call with a permission request, idle,
    close, resume with replay, and cancel.
- CI: Go 1.24 and stable run gofmt, vet, the generated-code check and `go test -race`. A separate
  informational job runs the Ogma end-to-end test against a pinned Ogma commit.

### Known limitations

- ACP v2 is still in beta upstream. A new schema release may change generated types in
  incompatible ways.
- No full turn has been run against `claude-agent-acp` or `codex-acp` yet, because both need a
  login. Both were checked to negotiate protocol version 2 with this SDK. The opt-in test
  `ACP_E2E_AGENT` runs a turn once you are logged in.
- ACP v1 is not supported.
- The only transport is stdio (newline-delimited JSON).
- The inbound queue is unbounded, so a slow notification handler makes memory grow instead of
  blocking the peer.

[Unreleased]: https://github.com/shqingda/acp-go/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/shqingda/acp-go/releases/tag/v0.1.0
