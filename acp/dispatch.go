package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"

	"github.com/shqingda/acp-go/jsonrpc"
)

// ExtensionHandler is implemented by an Agent or Client that handles
// extension methods, whose names start with "_". For an extension
// notification the result is ignored. Without an ExtensionHandler, extension
// requests get -32601 (method not found) and extension notifications are
// dropped.
type ExtensionHandler interface {
	HandleExtension(ctx context.Context, method string, params json.RawMessage) (any, error)
}

func dispatchExtension(ctx context.Context, h any, method string, params json.RawMessage) (any, error) {
	if strings.HasPrefix(method, "_") {
		if eh, ok := h.(ExtensionHandler); ok {
			return eh.HandleExtension(ctx, method, params)
		}
	}
	return nil, NewMethodNotFound(method)
}

// decodeParams decodes params into v. Missing params are an error unless the
// method allows them to be omitted.
func decodeParams(params json.RawMessage, v any, optional bool) error {
	if len(params) == 0 || bytes.Equal(bytes.TrimSpace(params), []byte("null")) {
		if optional {
			return nil
		}
		return NewInvalidParams("missing params")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return NewInvalidParams("invalid params: %v", err)
	}
	return nil
}

// Option configures a connection.
type Option func(*options)

type options struct {
	logger *slog.Logger
}

// WithLogger sets the logger for protocol problems, such as malformed
// messages or failing notification handlers. The default discards them.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

func newRPC(r io.Reader, w io.Writer, opts []Option) *jsonrpc.Conn {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	var rpcOpts []jsonrpc.Option
	if o.logger != nil {
		rpcOpts = append(rpcOpts, jsonrpc.WithLogger(o.logger))
	}
	return jsonrpc.NewConn(r, w, rpcOpts...)
}
