package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// marshalTagged encodes v, a variant struct, and adds the discriminator
// member key: value in front of its members.
func marshalTagged(key, value string, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(body) < 2 || body[0] != '{' {
		return nil, fmt.Errorf("acp: variant %q did not encode as an object", value)
	}
	k, _ := json.Marshal(key)
	val, _ := json.Marshal(value)
	var b bytes.Buffer
	b.Grow(len(body) + len(k) + len(val) + 2)
	b.WriteByte('{')
	b.Write(k)
	b.WriteByte(':')
	b.Write(val)
	if rest := bytes.TrimSpace(body[1:]); len(rest) > 0 && rest[0] != '}' {
		b.WriteByte(',')
	}
	b.Write(body[1:])
	return b.Bytes(), nil
}

// marshalOther encodes an unknown variant: its raw JSON when there is one,
// otherwise an object holding only the discriminator.
func marshalOther(key, value string, raw json.RawMessage) ([]byte, error) {
	if len(raw) > 0 {
		return raw, nil
	}
	return json.Marshal(map[string]string{key: value})
}

// readTag returns the string value of member key in the JSON object data,
// or "" when the member is absent.
func readTag(data []byte, key string) (string, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return "", err
	}
	if members == nil {
		return "", errors.New("expected an object, got null")
	}
	raw, ok := members[key]
	if !ok {
		return "", nil
	}
	var tag string
	if err := json.Unmarshal(raw, &tag); err != nil {
		return "", fmt.Errorf("%q must be a string: %w", key, err)
	}
	return tag, nil
}

// cloneRaw copies data: encoding/json may reuse the buffer it passes to
// UnmarshalJSON.
func cloneRaw(data []byte) json.RawMessage {
	return append(json.RawMessage(nil), data...)
}
