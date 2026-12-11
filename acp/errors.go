package acp

import (
	"fmt"

	"github.com/shqingda/acp-go/jsonrpc"
)

// Error is a JSON-RPC error object. Return one from a handler to choose the
// code the peer sees; calls return one when the peer answers with an error.
// Use errors.As to get at it.
type Error = jsonrpc.Error

// Error codes defined by JSON-RPC and by ACP.
const (
	ErrorCodeParseError                 = jsonrpc.CodeParseError
	ErrorCodeInvalidRequest             = jsonrpc.CodeInvalidRequest
	ErrorCodeMethodNotFound             = jsonrpc.CodeMethodNotFound
	ErrorCodeInvalidParams              = jsonrpc.CodeInvalidParams
	ErrorCodeInternalError              = jsonrpc.CodeInternalError
	ErrorCodeRequestCancelled           = jsonrpc.CodeRequestCancelled
	ErrorCodeAuthRequired               = -32000
	ErrorCodeResourceNotFound           = -32002
	ErrorCodeUnsupportedProtocolVersion = -32022
)

// NewMethodNotFound reports that the receiver does not implement method.
func NewMethodNotFound(method string) *Error {
	return jsonrpc.NewError(ErrorCodeMethodNotFound, "method not found: "+method)
}

// NewInvalidParams reports params that do not match the method's schema.
func NewInvalidParams(format string, args ...any) *Error {
	return jsonrpc.NewError(ErrorCodeInvalidParams, fmt.Sprintf(format, args...))
}

// NewInternalError reports a failure of the receiver itself.
func NewInternalError(format string, args ...any) *Error {
	return jsonrpc.NewError(ErrorCodeInternalError, fmt.Sprintf(format, args...))
}

// NewAuthRequired reports that the agent needs the user to authenticate
// before it can serve the request.
func NewAuthRequired(message string) *Error {
	if message == "" {
		message = "authentication required"
	}
	return jsonrpc.NewError(ErrorCodeAuthRequired, message)
}

// NewSessionNotFound reports an unknown session ID.
func NewSessionNotFound(id SessionID) *Error {
	return jsonrpc.NewError(ErrorCodeResourceNotFound, "session not found").
		WithData(SessionNotFoundErrorData{SessionID: id})
}

// NewUnsupportedProtocolVersion reports that the agent cannot speak the
// requested protocol version, listing the ones it can.
func NewUnsupportedProtocolVersion(requested ProtocolVersion, supported ...ProtocolVersion) *Error {
	return jsonrpc.NewError(ErrorCodeUnsupportedProtocolVersion, "unsupported protocol version").
		WithData(UnsupportedProtocolVersionErrorData{Requested: requested, Supported: supported})
}
