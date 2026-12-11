// Package acp implements version 2 of the Agent Client Protocol (ACP), the
// JSON-RPC protocol between code editors (clients) and AI coding agents.
//
// The protocol types are generated from the official schema (see
// SchemaVersion); the connections are written by hand on top of package
// jsonrpc.
//
// # Clients
//
// A client starts or connects to an agent and drives it:
//
//	proc, err := acp.StartAgent(exec.Command("claude-agent-acp"), myClient)
//	info, err := proc.Initialize(ctx, &acp.InitializeRequest{
//		ProtocolVersion: acp.CurrentProtocolVersion,
//		Info:            acp.Implementation{Name: "my-editor", Version: "1.0.0"},
//	})
//	sess, err := proc.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/abs/path"})
//	_, err = proc.Prompt(ctx, &acp.PromptRequest{
//		SessionID: sess.SessionID,
//		Prompt:    []acp.ContentBlock{acp.TextBlock("hello")},
//	})
//
// myClient implements Client. It receives the agent's streamed output in
// SessionUpdate, and the turn ends with a "state_update" whose state is
// idle. Package state folds those updates into a session snapshot.
//
// # Agents
//
// An agent implements Agent and serves one connection, usually on stdio:
//
//	conn := acp.NewAgentConn(os.Stdin, os.Stdout)
//	err := conn.Serve(&myAgent{conn: conn})
//
// # Unions
//
// ACP has many tagged unions, such as ContentBlock and SessionUpdate. Each
// is a struct with one field, Variant, that holds a pointer to one variant
// type. Read it with a type switch:
//
//	switch v := update.Update.Variant.(type) {
//	case *acp.AgentMessageChunk:
//		...
//	case *acp.OtherSessionUpdate:
//		// a variant this SDK does not know; v.Raw has the JSON
//	}
//
// Every union has an Other variant, so a newer peer never breaks decoding.
//
// # Tolerant decoding
//
// Besides open unions and open enums, decoding follows the schema's
// tolerance marks: a field marked x-deserialize-default-on-error that holds
// an invalid value decodes as its default (nil, or an unset Patch), and a
// list marked x-deserialize-skip-invalid-items drops the items that do not
// decode. One malformed field therefore does not fail a whole message.
// Fields without a mark are decoded strictly.
//
// # Patches
//
// Update types that patch a stored entity, such as ToolCallUpdate, use
// Patch[T] for their optional fields: an unset Patch leaves the stored value
// as it is, a null Patch clears it, and a set Patch replaces it.
//
// # Optional methods
//
// Agent and Client list only the methods every implementation needs. Each
// other method has its own one-method interface, such as ListSessionsHandler.
// Implement the ones you support; the connection answers the rest with
// "method not found". Assert them at compile time, so that a signature change
// in a later schema breaks the build instead of silently disabling a method:
//
//	var _ acp.ListSessionsHandler = (*myAgent)(nil)
//
// # Session state
//
// Package github.com/shqingda/acp-go/state applies session/update
// notifications to a snapshot of the session (messages, tool calls,
// terminals, plans), following the update rules the schema defines.
//
// # Versions
//
// This package speaks protocol version 2 (CurrentProtocolVersion) and is
// generated from ACP schema release SchemaVersion. Until ACP v2 is final,
// a new schema release may change generated types in incompatible ways.
package acp

//go:generate go run ../internal/acpgen -schema ../schema -out .

// CurrentProtocolVersion is the protocol version this package speaks. Send
// it in InitializeRequest; an agent that answers with another version does
// not speak ACP v2.
const CurrentProtocolVersion ProtocolVersion = 2
