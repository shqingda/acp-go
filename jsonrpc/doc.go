// Package jsonrpc implements JSON-RPC 2.0 over a byte stream that carries one
// message per line, as ACP's stdio transport does.
//
// It is deliberately small: no batches (a batch is answered with an
// invalid-request error), IDs are strings or integers only, and cancellation
// uses ACP's "$/cancel_request" notification. It knows nothing about ACP
// methods; package acp builds the typed protocol on top of it.
//
// # Concurrency
//
// A Conn runs two goroutines. The read loop decodes messages, delivers
// responses to waiting calls, and appends requests and notifications to an
// unbounded queue. The dispatcher takes them off the queue in wire order: it
// runs a notification handler to completion before it looks at the next
// message, and it starts each request handler on its own goroutine. So
// notification handlers see notifications in order, and a request handler
// starts only after every notification received before the request has been
// handled. Request handlers run concurrently with each other and with later
// notifications.
//
// Because responses bypass the queue, a handler may call Call on the same
// connection without deadlocking.
package jsonrpc
