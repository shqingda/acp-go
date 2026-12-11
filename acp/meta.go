package acp

import "maps"

// Meta is the "_meta" object that ACP lets either side attach to most
// messages. Implementations must not give meaning to keys they do not
// recognize.
type Meta map[string]any

// ApplyPatch returns the result of applying patch to m, following ACP's
// metadata patch rule: keys the patch leaves out are unchanged, a key set to
// null (nil) is removed, and any other value replaces the stored one without
// merging nested objects. m itself is not modified.
func (m Meta) ApplyPatch(patch Meta) Meta {
	out := maps.Clone(m)
	if out == nil {
		out = Meta{}
	}
	for k, v := range patch {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ApplyMetaPatch applies a _meta Patch to the stored metadata *dst: unset
// leaves it, null clears it, and an object patches it by top-level key.
func ApplyMetaPatch(dst *Meta, p Patch[Meta]) {
	switch {
	case p.IsNull():
		*dst = nil
	case p.IsSet():
		v, _ := p.Get()
		*dst = dst.ApplyPatch(v)
	}
}
