package acp

import "encoding/json"

// Ptr returns a pointer to v, for the optional fields of request structs:
// Title: acp.Ptr("x").
func Ptr[T any](v T) *T { return &v }

// TextBlock returns a text content block.
func TextBlock(text string) ContentBlock {
	return ContentBlock{Variant: &TextContent{Text: text}}
}

// ImageBlock returns an image content block holding base64-encoded data.
func ImageBlock(base64Data string, mimeType MediaType) ContentBlock {
	return ContentBlock{Variant: &ImageContent{Data: base64Data, MIMEType: mimeType}}
}

// ResourceLinkBlock returns a content block that links to a resource the
// agent can fetch itself.
func ResourceLinkBlock(name, uri string) ContentBlock {
	return ContentBlock{Variant: &ResourceLink{Name: name, URI: uri}}
}

// TextResourceBlock returns a content block that embeds a text resource.
func TextResourceBlock(uri, text string) ContentBlock {
	return ContentBlock{Variant: &EmbeddedResource{
		Resource: EmbeddedResourceResource{Variant: &TextResourceContents{URI: uri, Text: text}},
	}}
}

// Text returns the text of a text content block, and false for any other
// kind of block.
func (b ContentBlock) Text() (string, bool) {
	if t, ok := b.Variant.(*TextContent); ok {
		return t.Text, true
	}
	return "", false
}

// SetConfigOptionValue returns the params that select value for a "select"
// config option.
func SetConfigOptionValue(session SessionID, config SessionConfigID, value SessionConfigValueID) *SetSessionConfigOptionRequest {
	raw, _ := json.Marshal(value)
	return &SetSessionConfigOptionRequest{SessionID: session, ConfigID: config, Type: SessionConfigValueTypeID, Value: raw}
}

// SetConfigOptionBool returns the params that set a "boolean" config option.
func SetConfigOptionBool(session SessionID, config SessionConfigID, value bool) *SetSessionConfigOptionRequest {
	raw, _ := json.Marshal(value)
	return &SetSessionConfigOptionRequest{SessionID: session, ConfigID: config, Type: SessionConfigValueTypeBoolean, Value: raw}
}

// SelectedOutcome returns a permission response that picks option.
func SelectedOutcome(option PermissionOptionID) *RequestPermissionResponse {
	return &RequestPermissionResponse{Outcome: RequestPermissionOutcome{
		Variant: &SelectedPermissionOutcome{OptionID: option},
	}}
}

// CancelledOutcome returns a permission response for a request the user
// dismissed, or that the turn's cancellation made moot.
func CancelledOutcome() *RequestPermissionResponse {
	return &RequestPermissionResponse{Outcome: RequestPermissionOutcome{
		Variant: &CancelledPermissionOutcome{},
	}}
}
