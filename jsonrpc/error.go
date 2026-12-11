package jsonrpc

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Standard JSON-RPC 2.0 error codes, plus the request-cancelled code that ACP
// shares with LSP.
const (
	CodeParseError       = -32700
	CodeInvalidRequest   = -32600
	CodeMethodNotFound   = -32601
	CodeInvalidParams    = -32602
	CodeInternalError    = -32603
	CodeRequestCancelled = -32800
)

// ErrClosed is returned by calls on a connection that has stopped reading,
// and by calls that were waiting for a response when it stopped.
var ErrClosed = errors.New("jsonrpc: connection closed")

// Error is a JSON-RPC error object. It implements error, so a handler can
// return one to choose the code the peer sees, and Call returns one when the
// peer answers with an error.
type Error struct {
	Code    int64           `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	if len(e.Data) > 0 {
		return fmt.Sprintf("jsonrpc error %d: %s (data: %s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// NewError returns an Error with the given code and message and no data.
func NewError(code int64, message string) *Error {
	return &Error{Code: code, Message: message}
}

// WithData returns a copy of e whose data is v encoded as JSON. If v cannot be
// encoded, the copy has no data.
func (e *Error) WithData(v any) *Error {
	out := *e
	if b, err := json.Marshal(v); err == nil {
		out.Data = b
	} else {
		out.Data = nil
	}
	return &out
}

// ErrorCode returns the JSON-RPC code carried by err, if err is or wraps an
// *Error, and 0 otherwise.
func ErrorCode(err error) int64 {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}
