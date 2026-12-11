package acp

// The unions in this file have no discriminator member: their variants are
// told apart by shape, which the generator does not attempt.

import (
	"encoding/json"
	"errors"
	"fmt"
)

// EmbeddedResourceResource is the content of an embedded resource: text or
// binary. Variant holds *TextResourceContents, *BlobResourceContents, or
// *OtherEmbeddedResourceResource.
type EmbeddedResourceResource struct {
	Variant EmbeddedResourceResourceVariant
}

// EmbeddedResourceResourceVariant is implemented by the variants of
// EmbeddedResourceResource.
type EmbeddedResourceResourceVariant interface{ isEmbeddedResourceResource() }

// OtherEmbeddedResourceResource is resource content with neither "text" nor
// "blob", kept verbatim.
type OtherEmbeddedResourceResource struct {
	Raw json.RawMessage
}

func (*TextResourceContents) isEmbeddedResourceResource()          {}
func (*BlobResourceContents) isEmbeddedResourceResource()          {}
func (*OtherEmbeddedResourceResource) isEmbeddedResourceResource() {}

// MarshalJSON encodes the variant.
func (u EmbeddedResourceResource) MarshalJSON() ([]byte, error) {
	switch v := u.Variant.(type) {
	case *TextResourceContents:
		return json.Marshal(v)
	case *BlobResourceContents:
		return json.Marshal(v)
	case *OtherEmbeddedResourceResource:
		return v.Raw, nil
	case nil:
		return nil, errors.New("acp: EmbeddedResourceResource has no variant")
	default:
		return nil, fmt.Errorf("acp: %T is not an EmbeddedResourceResource variant", v)
	}
}

// UnmarshalJSON picks the variant by the presence of "text" or "blob".
func (u *EmbeddedResourceResource) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	switch {
	case members["text"] != nil:
		v := new(TextResourceContents)
		if err := json.Unmarshal(data, v); err != nil {
			return err
		}
		u.Variant = v
	case members["blob"] != nil:
		v := new(BlobResourceContents)
		if err := json.Unmarshal(data, v); err != nil {
			return err
		}
		u.Variant = v
	default:
		u.Variant = &OtherEmbeddedResourceResource{Raw: cloneRaw(data)}
	}
	return nil
}

// MultiSelectItems describes the items of a multi-select elicitation field.
// Variant holds *StringMultiSelectItems ("type": "string"),
// *TitledMultiSelectItems (an "anyOf" list without "type"), or
// *OtherMultiSelectItems.
type MultiSelectItems struct {
	Variant MultiSelectItemsVariant
}

// MultiSelectItemsVariant is implemented by the variants of MultiSelectItems.
type MultiSelectItemsVariant interface{ isMultiSelectItems() }

// OtherMultiSelectItems is a MultiSelectItems shape this SDK does not know,
// kept verbatim.
type OtherMultiSelectItems struct {
	Type string
	Raw  json.RawMessage
}

func (*StringMultiSelectItems) isMultiSelectItems() {}
func (*TitledMultiSelectItems) isMultiSelectItems() {}
func (*OtherMultiSelectItems) isMultiSelectItems()  {}

// MarshalJSON encodes the variant.
func (u MultiSelectItems) MarshalJSON() ([]byte, error) {
	switch v := u.Variant.(type) {
	case *StringMultiSelectItems:
		return marshalTagged("type", "string", v)
	case *TitledMultiSelectItems:
		return json.Marshal(v)
	case *OtherMultiSelectItems:
		return marshalOther("type", v.Type, v.Raw)
	case nil:
		return nil, errors.New("acp: MultiSelectItems has no variant")
	default:
		return nil, fmt.Errorf("acp: %T is not a MultiSelectItems variant", v)
	}
}

// UnmarshalJSON picks the variant by "type", or by "anyOf" when there is no
// "type".
func (u *MultiSelectItems) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	tag, err := readTag(data, "type")
	if err != nil {
		return err
	}
	switch {
	case tag == "string":
		v := new(StringMultiSelectItems)
		if err := json.Unmarshal(data, v); err != nil {
			return err
		}
		u.Variant = v
	case members["type"] == nil && members["anyOf"] != nil:
		v := new(TitledMultiSelectItems)
		if err := json.Unmarshal(data, v); err != nil {
			return err
		}
		u.Variant = v
	default:
		u.Variant = &OtherMultiSelectItems{Type: tag, Raw: cloneRaw(data)}
	}
	return nil
}

// SessionConfigSelectOptions are the choices of a select config option:
// either a flat list (Options) or a list of groups (Groups). Exactly one of
// the two is set.
type SessionConfigSelectOptions struct {
	Options []SessionConfigSelectOption
	Groups  []SessionConfigSelectGroup
}

// MarshalJSON encodes whichever list is set.
func (o SessionConfigSelectOptions) MarshalJSON() ([]byte, error) {
	if o.Groups != nil {
		return json.Marshal(o.Groups)
	}
	if o.Options == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(o.Options)
}

// UnmarshalJSON tells groups from options by the "groupId" member of the
// first element.
func (o *SessionConfigSelectOptions) UnmarshalJSON(data []byte) error {
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	*o = SessionConfigSelectOptions{}
	if len(items) > 0 && items[0]["groupId"] != nil {
		return json.Unmarshal(data, &o.Groups)
	}
	return json.Unmarshal(data, &o.Options)
}

// ElicitationContentValue is the value of one field of an accepted
// elicitation form: a string, a number, a bool, or a []string when encoding.
// Decoded values follow encoding/json's rules for any (numbers are float64,
// arrays are []any).
type ElicitationContentValue = any
