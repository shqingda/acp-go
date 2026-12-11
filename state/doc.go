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
