package main

import (
	"bytes"
	"fmt"
	"strings"
)

// flattenDefs 列出分支字段高度重叠的定义。合并成一个结构体，判别字段使用开放枚举。
var flattenDefs = map[string]string{ // def -> Go name of the discriminator enum ("" if none)
	"IdleStateUpdate":               "StopReason",
	"CreateElicitationResponse":     "ElicitationAction",
	"SetSessionConfigOptionRequest": "SessionConfigValueType",
	"ElicitationFormMode":           "",
	"ElicitationUrlMode":            "",
}

// variantNames 为同一联合里复用相同 Schema 类型的不同分支指定独立名称。
var variantNames = map[string]string{
	"SessionUpdate/user_message_chunk":  "UserMessageChunk",
	"SessionUpdate/agent_message_chunk": "AgentMessageChunk",
	"SessionUpdate/agent_thought_chunk": "AgentThoughtChunk",
}

type branch struct {
	disc    string // discriminator value; "" for the other branch
	ref     string
	other   bool
	schema  *object
	goType  string
	derived bool // goType is a new type rather than the ref's own
}

type union struct {
	def      string
	discKey  string
	branches []*branch
	merged   bool // the def has shared properties, merged into each variant
}

// discUnion 根据常量判别字段识别 anyOf 的分支。
func (g *generator) discUnion(def string, d *object) *union {
	any := d.arr("anyOf")
	if len(any) == 0 {
		return nil
	}
	u := &union{def: def, merged: d.has("properties")}
	for _, a := range any {
		bo := a.(*object)
		b := &branch{schema: bo, ref: refName(bo)}
		if bo.str("title") == "other" {
			b.other = true
		}
		props := bo.obj("properties")
		if props != nil {
			for _, k := range props.keys {
				p := props.obj(k)
				if p.has("const") {
					if u.discKey != "" && u.discKey != k {
						return nil
					}
					u.discKey = k
					b.disc, _ = p.get("const").(string)
				} else if b.other && u.discKey == "" && k != "" {
					// the other branch's discriminator has no const
				}
			}
		}
		if !b.other && b.disc == "" {
			return nil
		}
		u.branches = append(u.branches, b)
	}
	if u.discKey == "" {
		return nil
	}
	counts := map[string]int{}
	for _, b := range u.branches {
		if b.ref != "" {
			counts[b.ref]++
		}
	}
	for _, b := range u.branches {
		if b.other {
			b.goType = "Other" + goName(def)
			continue
		}
		key := def + "/" + b.disc
		switch {
		case variantNames[key] != "":
			b.goType, b.derived = variantNames[key], true
		case b.ref != "" && counts[b.ref] == 1:
			b.goType = goName(b.ref)
			if u.merged {
				g.absorbed[b.ref] = true
			}
		default:
			b.goType, b.derived = goName(def)+goName(b.disc), true
		}
	}
	return u
}

type flattened struct {
	fields   []field
	enumName string
	discKey  string
	discVals []enumValue
	discDesc string // the discriminator field's description
}

// flatten 合并所有分支的字段。仅当每个分支都要求时才标为必填，类型冲突时保留原始 JSON。
func (g *generator) flatten(def string) *flattened {
	d := g.defs.obj(def)
	type merged struct {
		f        field
		shared   bool
		required int
		types    map[string]bool
	}
	var order []string
	byName := map[string]*merged{}
	get := func(f field) *merged {
		m := byName[f.json]
		if m == nil {
			m = &merged{f: f, types: map[string]bool{}}
			byName[f.json] = m
			order = append(order, f.json)
		}
		return m
	}
	for _, f := range g.fields(d) {
		get(f).shared = true
	}

	alts := d.arr("anyOf")
	if alts == nil {
		alts = d.arr("oneOf")
	}
	out := &flattened{enumName: flattenDefs[def]}
	nAlts := 0
	for _, a := range alts {
		ao := a.(*object)
		if ao.str("title") == "other" {
			continue
		}
		nAlts++
		var fs []field
		for _, x := range ao.arr("allOf") {
			if r := refName(x.(*object)); r != "" {
				fs = append(fs, g.fields(g.defs.obj(r))...)
			}
		}
		for _, f := range g.fields(ao) {
			if c, ok := f.schema.get("const").(string); ok {
				out.discKey = f.json
				if out.discDesc == "" {
					out.discDesc = f.schema.str("description")
				}
				out.discVals = append(out.discVals, enumValue{c, ao.str("description")})
			}
			fs = append(fs, f)
		}
		for _, f := range fs {
			m := get(f)
			if m.shared {
				continue
			}
			if !f.schema.has("const") {
				t, _ := g.typeExpr(f.schema, f.json)
				m.types[t] = true
			}
			if f.required {
				m.required++
			}
		}
	}
	if out.enumName != "" && out.discKey == "" {
		g.fail("%s: no discriminator found for flattening", def)
	}
	for _, k := range order {
		m := byName[k]
		f := m.f
		if !m.shared {
			f.required = m.required == nAlts
		}
		if len(m.types) > 1 {
			f.typ = "json.RawMessage"
		}
		if k == out.discKey && out.enumName != "" {
			f.typ = out.enumName
		}
		out.fields = append(out.fields, f)
	}
	return out
}

// structFields 返回结构体最终使用的字段，包括按规则合并的分支字段。
func (g *generator) structFields(def string) []field {
	if _, ok := flattenDefs[def]; ok {
		return g.flatten(def).fields
	}
	return g.fields(g.defs.obj(def))
}

func (g *generator) emitFlattenEnum(b *bytes.Buffer, def string) {
	f := g.flatten(def)
	if f.enumName != "" {
		desc := f.discDesc
		if desc == "" {
			desc = fmt.Sprintf("The value of %q in %s.", f.discKey, goName(def))
		}
		g.emitEnum(b, f.enumName, desc, f.discVals)
	}
}

func (g *generator) emitFlatten(b *bytes.Buffer, def string, d *object) {
	g.emitFlattenEnum(b, def)
	g.emitStruct(b, goName(def), d.str("description"), g.flatten(def).fields, false)
}

func (g *generator) emitUnion(b *bytes.Buffer, u *union, d *object) {
	gn := goName(u.def)
	iface := gn + "Variant"
	discGo := goName(u.discKey)

	var variants []string
	for _, br := range u.branches {
		variants = append(variants, "*"+br.goType)
	}
	doc := typeDoc(gn, d.str("description"))
	doc += fmt.Sprintf("\n\nIt is a union, discriminated by %q. Variant holds one of %s.", u.discKey, strings.Join(variants, ", "))
	writeDoc(b, "", doc)
	fmt.Fprintf(b, "type %s struct {\n\tVariant %s\n}\n\n", gn, iface)
	fmt.Fprintf(b, "// %s is implemented by the variants of %s.\n", iface, gn)
	fmt.Fprintf(b, "type %s interface{ is%s() }\n\n", iface, gn)

	for _, br := range u.branches {
		switch {
		case br.other:
			fmt.Fprintf(b, "// %s is a %s variant this SDK does not know. It keeps the whole\n// object, so that it encodes back unchanged.\n", br.goType, gn)
			fmt.Fprintf(b, "type %s struct {\n\t%s string\n\tRaw json.RawMessage\n}\n\n", br.goType, discGo)
		case u.merged && (br.derived || g.absorbed[br.ref]):
			fs := g.fields(d)
			if br.ref != "" {
				fs = append(fs, g.structFields(br.ref)...)
			}
			desc := fmt.Sprintf("%s is the %q variant of %s.", br.goType, br.disc, gn)
			if br.ref != "" && !br.derived {
				desc = g.defs.obj(br.ref).str("description")
			}
			g.emitStruct(b, br.goType, desc, fs, false)
		case br.derived:
			fmt.Fprintf(b, "// %s is the %q variant of %s.\n", br.goType, br.disc, gn)
			if br.ref != "" {
				fmt.Fprintf(b, "type %s %s\n\n", br.goType, goName(br.ref))
				// A defined type does not inherit methods, so forward the
				// base type's tolerant decoding.
				if g.hasTolerantFields(g.structFields(br.ref), g.patchTypes[br.ref]) {
					fmt.Fprintf(b, "// UnmarshalJSON decodes like %s.\n", goName(br.ref))
					fmt.Fprintf(b, "func (x *%s) UnmarshalJSON(data []byte) error {\n\treturn (*%s)(x).UnmarshalJSON(data)\n}\n\n", br.goType, goName(br.ref))
				}
			} else {
				fmt.Fprintf(b, "type %s struct{}\n\n", br.goType)
			}
		}
		fmt.Fprintf(b, "func (*%s) is%s() {}\n\n", br.goType, gn)
	}

	// MarshalJSON
	fmt.Fprintf(b, "// MarshalJSON writes the variant with its %q member.\n", u.discKey)
	fmt.Fprintf(b, "func (u %s) MarshalJSON() ([]byte, error) {\n\tswitch v := u.Variant.(type) {\n", gn)
	for _, br := range u.branches {
		if br.other {
			fmt.Fprintf(b, "\tcase *%s:\n\t\treturn marshalOther(%q, v.%s, v.Raw)\n", br.goType, u.discKey, discGo)
		} else {
			fmt.Fprintf(b, "\tcase *%s:\n\t\treturn marshalTagged(%q, %q, v)\n", br.goType, u.discKey, br.disc)
		}
	}
	fmt.Fprintf(b, "\tcase nil:\n\t\treturn nil, fmt.Errorf(\"acp: %s has no variant\")\n", gn)
	fmt.Fprintf(b, "\tdefault:\n\t\treturn nil, fmt.Errorf(\"acp: %%T is not a %s variant\", v)\n\t}\n}\n\n", gn)

	// UnmarshalJSON
	fmt.Fprintf(b, "// UnmarshalJSON picks the variant by the %q member.\n", u.discKey)
	fmt.Fprintf(b, "func (u *%s) UnmarshalJSON(data []byte) error {\n", gn)
	fmt.Fprintf(b, "\ttag, err := readTag(data, %q)\n\tif err != nil {\n\t\treturn fmt.Errorf(\"acp: decoding %s: %%w\", err)\n\t}\n", u.discKey, gn)
	b.WriteString("\tswitch tag {\n")
	var otherType string
	for _, br := range u.branches {
		if br.other {
			otherType = br.goType
			continue
		}
		fmt.Fprintf(b, "\tcase %q:\n\t\tv := new(%s)\n\t\tif err := json.Unmarshal(data, v); err != nil {\n\t\t\treturn err\n\t\t}\n\t\tu.Variant = v\n", br.disc, br.goType)
	}
	if otherType == "" {
		g.fail("%s: union has no other branch", u.def)
	}
	fmt.Fprintf(b, "\tdefault:\n\t\tu.Variant = &%s{%s: tag, Raw: cloneRaw(data)}\n\t}\n\treturn nil\n}\n\n", otherType, discGo)
}
