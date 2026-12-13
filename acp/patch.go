package acp

import (
	"bytes"
	"encoding/json"
)

// Patch 表示更新中的可选字段。缺失时保留原值，null 清空，显式赋值时替换，包括零值。
//
// Patch is an optional field of an update that changes a stored value. On
// the wire it has three states, and so does Patch:
//
//   - unset (the zero value): the member is absent; the stored value stays;
//   - null: the member is null; the stored value is cleared;
//   - set: the member holds a value, which replaces the stored one.
//
// A *T could only tell "absent" from "present". In TypeScript terms, Patch
// is T | null | undefined with undefined kept distinct from null.
//
// Fields of type Patch are tagged `json:",omitzero"`, which (since Go 1.24)
// leaves the member out when IsZero reports true, that is, when the Patch is
// unset. omitempty would not do: it never omits a struct.
type Patch[T any] struct {
	value T
	state patchState
}

type patchState uint8

const (
	patchUnset patchState = iota
	patchNull
	patchSet
)

// PatchSet returns a Patch that replaces the stored value with v.
func PatchSet[T any](v T) Patch[T] { return Patch[T]{value: v, state: patchSet} }

// PatchNull returns a Patch that clears the stored value.
func PatchNull[T any]() Patch[T] { return Patch[T]{state: patchNull} }

// PatchFromPtr returns PatchSet(*p), or an unset Patch when p is nil.
func PatchFromPtr[T any](p *T) Patch[T] {
	if p == nil {
		return Patch[T]{}
	}
	return PatchSet(*p)
}

// Get returns the value and true for a set Patch, and the zero value and
// false otherwise.
func (p Patch[T]) Get() (T, bool) { return p.value, p.state == patchSet }

// Ptr returns a pointer to a copy of the value of a set Patch, and nil
// otherwise.
func (p Patch[T]) Ptr() *T {
	if p.state != patchSet {
		return nil
	}
	v := p.value
	return &v
}

// IsSet reports whether p replaces the stored value.
func (p Patch[T]) IsSet() bool { return p.state == patchSet }

// IsNull reports whether p clears the stored value.
func (p Patch[T]) IsNull() bool { return p.state == patchNull }

// IsUnset reports whether p leaves the stored value unchanged.
func (p Patch[T]) IsUnset() bool { return p.state == patchUnset }

// IsZero reports whether p is unset. encoding/json calls it for omitzero.
func (p Patch[T]) IsZero() bool { return p.state == patchUnset }

// ApplyTo updates *dst: a set Patch stores its value, a null Patch stores
// the zero value, and an unset Patch does nothing. It reports whether *dst
// was written.
func (p Patch[T]) ApplyTo(dst *T) bool {
	switch p.state {
	case patchSet:
		*dst = p.value
		return true
	case patchNull:
		var zero T
		*dst = zero
		return true
	}
	return false
}

// ApplyToPtr is ApplyTo for a stored value kept behind a pointer, where nil
// means "no value": a null Patch stores nil.
func (p Patch[T]) ApplyToPtr(dst **T) bool {
	switch p.state {
	case patchSet:
		*dst = p.Ptr()
		return true
	case patchNull:
		*dst = nil
		return true
	}
	return false
}

// MarshalJSON writes null for a null Patch and the value for a set one. An
// unset Patch also writes null, but a field tagged omitzero is left out
// before MarshalJSON is ever called.
func (p Patch[T]) MarshalJSON() ([]byte, error) {
	if p.state != patchSet {
		return []byte("null"), nil
	}
	return json.Marshal(p.value)
}

// UnmarshalJSON reads null as a null Patch and anything else as a set one.
// encoding/json calls it only for members that are present, so an absent
// member leaves the Patch unset.
func (p *Patch[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*p = PatchNull[T]()
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*p = PatchSet(v)
	return nil
}
