package acp

import (
	"bytes"
	"encoding/json"
)

// Helpers for the tolerant decoding the schema asks for. The generated
// UnmarshalJSON methods call them for fields marked
// x-deserialize-default-on-error or x-deserialize-skip-invalid-items, so a
// peer that sends one malformed value (an unknown shape in a capabilities
// object, one bad item in a list) does not make the whole message fail.

// decodeOrDefault decodes raw into *dst. If raw does not decode, *dst gets
// its default: the zero value, which is nil for pointers, slices and maps,
// and unset for a Patch.
func decodeOrDefault[T any](raw json.RawMessage, dst *T) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		var zero T
		*dst = zero
		return
	}
	*dst = v
}

// decodeItems decodes a JSON array, dropping the items that do not decode.
// It fails only when raw is not an array (or null, which gives nil).
func decodeItems[T any](raw json.RawMessage) ([]T, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, nil
	}
	out := make([]T, 0, len(items))
	for _, item := range items {
		var v T
		if err := json.Unmarshal(item, &v); err == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

// decodeSliceItems decodes an array field, dropping invalid items. If raw is
// not an array at all, the field gets its default when orDefault is set, and
// decoding fails otherwise.
func decodeSliceItems[T any](raw json.RawMessage, dst *[]T, orDefault bool) error {
	items, err := decodeItems[T](raw)
	if err != nil {
		if orDefault {
			*dst = nil
			return nil
		}
		return err
	}
	*dst = items
	return nil
}

// decodePatchItems is decodeSliceItems for a Patch of an array: null is a
// null Patch, an array is a set Patch of its valid items, and anything else
// is an unset Patch when orDefault is set, or an error.
func decodePatchItems[T any](raw json.RawMessage, dst *Patch[[]T], orDefault bool) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		*dst = PatchNull[[]T]()
		return nil
	}
	items, err := decodeItems[T](raw)
	if err != nil {
		if orDefault {
			*dst = Patch[[]T]{}
			return nil
		}
		return err
	}
	if items == nil {
		items = []T{}
	}
	*dst = PatchSet(items)
	return nil
}
