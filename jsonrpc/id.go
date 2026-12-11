package jsonrpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// ID is a JSON-RPC request ID. ACP allows only strings and integers, so an ID
// holds exactly one of the two. The zero ID is invalid and never appears on
// the wire.
//
// ID is comparable, so it can be used as a map key.
type ID struct {
	str  string
	num  int64
	kind idKind
}

type idKind uint8

const (
	idInvalid idKind = iota
	idNumber
	idString
)

// Int64ID returns a numeric ID.
func Int64ID(n int64) ID { return ID{num: n, kind: idNumber} }

// StringID returns a string ID.
func StringID(s string) ID { return ID{str: s, kind: idString} }

// IsValid reports whether id holds a string or a number.
func (id ID) IsValid() bool { return id.kind != idInvalid }

// Int64 returns the numeric value of id and whether id is numeric.
func (id ID) Int64() (int64, bool) { return id.num, id.kind == idNumber }

// Str returns the string value of id and whether id is a string.
func (id ID) Str() (string, bool) { return id.str, id.kind == idString }

// String formats id for logs: numbers as digits, strings quoted.
func (id ID) String() string {
	switch id.kind {
	case idNumber:
		return strconv.FormatInt(id.num, 10)
	case idString:
		return strconv.Quote(id.str)
	default:
		return "<invalid>"
	}
}

// MarshalJSON implements json.Marshaler.
func (id ID) MarshalJSON() ([]byte, error) {
	switch id.kind {
	case idNumber:
		return strconv.AppendInt(nil, id.num, 10), nil
	case idString:
		return json.Marshal(id.str)
	default:
		return nil, errors.New("jsonrpc: cannot marshal an invalid ID")
	}
}

// UnmarshalJSON implements json.Unmarshaler. It accepts a JSON string or a
// JSON integer that fits in an int64, and rejects everything else, null
// included.
func (id *ID) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return errors.New("jsonrpc: empty ID")
	}
	switch data[0] {
	case '"':
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*id = StringID(s)
		return nil
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		n, err := strconv.ParseInt(string(data), 10, 64)
		if err != nil {
			return fmt.Errorf("jsonrpc: ID %s is not an integer", data)
		}
		*id = Int64ID(n)
		return nil
	default:
		return fmt.Errorf("jsonrpc: ID must be a string or an integer, got %s", data)
	}
}
