package main

import (
	"bytes"
	"fmt"
	"strings"
)

func (g *generator) typeName(def string) string {
	if t, ok := refTypes[def]; ok {
		return t
	}
	return goName(def)
}

// typeExpr 返回 Go 类型表达式，以及 Schema 是否允许 null。
func (g *generator) typeExpr(s *object, jsonName string) (string, bool) {
	if s == nil {
		return "json.RawMessage", true
	}
	if r := refName(s); r != "" {
		return g.typeName(r), false
	}
	if any := s.arr("anyOf"); len(any) == 2 {
		var other *object
		null := false
		for _, a := range any {
			ao := a.(*object)
			if ao.str("type") == "null" {
				null = true
			} else {
				other = ao
			}
		}
		if null && other != nil {
			t, _ := g.typeExpr(other, jsonName)
			return t, true
		}
	}
	var base string
	nullable := false
	switch t := s.get("type").(type) {
	case string:
		base = t
	case []any:
		for _, x := range t {
			if x == "null" {
				nullable = true
			} else {
				base = x.(string)
			}
		}
	}
	switch base {
	case "string":
		return "string", nullable
	case "integer":
		switch s.str("format") {
		case "uint64":
			return "uint64", nullable
		case "uint32":
			return "uint32", nullable
		case "uint16":
			return "uint16", nullable
		case "int32":
			return "int32", nullable
		default:
			return "int64", nullable
		}
	case "number":
		return "float64", nullable
	case "boolean":
		return "bool", nullable
	case "array":
		it, _ := g.typeExpr(s.obj("items"), "")
		return "[]" + it, nullable
	case "object":
		if jsonName == "_meta" {
			return "Meta", nullable
		}
		if ap := s.obj("additionalProperties"); ap != nil {
			vt, _ := g.typeExpr(ap, "")
			return "map[string]" + vt, nullable
		}
		if s.has("properties") {
			g.fail("inline object types are not supported (property %q)", jsonName)
		}
		return "map[string]any", nullable
	case "":
		// An unconstrained value, such as a tool's raw input.
		return "json.RawMessage", true
	}
	g.fail("unsupported schema type %q (property %q)", base, jsonName)
	return "any", nullable
}

// refLike 判断类型本身能否表示 nil，避免给切片、映射等可选字段再套指针。
func refLike(t string) bool {
	return strings.HasPrefix(t, "[]") || strings.HasPrefix(t, "map[") ||
		t == "json.RawMessage" || t == "Meta" || t == "any" || t == "ElicitationContentValue"
}

// goField 保存生成后的字段名、类型和标签，并保留原字段供容错解码使用。
type goField struct {
	name, typ, tag string
	f              field
}

func (g *generator) goField(f field, patch bool) goField {
	t, nullable := g.typeExpr(f.schema, f.json)
	if f.typ != "" {
		t = f.typ
	}
	tag := f.json
	switch {
	case f.required && !nullable:
	case f.required:
		if !refLike(t) {
			t = "*" + t
		}
	case patch && nullable:
		t = "Patch[" + t + "]"
		tag += ",omitzero"
	case refLike(t):
		tag += ",omitempty"
	default:
		t = "*" + t
		tag += ",omitempty"
	}
	return goField{name: goName(f.json), typ: t, tag: tag, f: f}
}

func (g *generator) fieldDecl(b *bytes.Buffer, f field, patch bool) {
	gf := g.goField(f, patch)
	writeDoc(b, "\t", f.schema.str("description"))
	fmt.Fprintf(b, "\t%s %s `json:%q`\n", gf.name, gf.typ, gf.tag)
}

// Schema 可要求错误字段回退到零值，或只跳过数组中的无效元素。
// 可选数组遇到 null 时由 encoding/json 自行处理。

func defaultOnError(f field) bool { return f.schema.get("x-deserialize-default-on-error") == true }
func skipInvalidItems(f field) bool {
	return f.schema.get("x-deserialize-skip-invalid-items") == true
}

// tolerant 判断字段是否需要单独解码。原始 JSON 无需额外处理。
func tolerant(gf goField) bool {
	if gf.typ == "json.RawMessage" || gf.typ == "Patch[json.RawMessage]" {
		return false
	}
	return defaultOnError(gf.f) || skipInvalidItems(gf.f)
}

// hasTolerantFields 决定是否为整个结构体生成 UnmarshalJSON。
func (g *generator) hasTolerantFields(fs []field, patch bool) bool {
	for _, f := range fs {
		if tolerant(g.goField(f, patch)) {
			return true
		}
	}
	return false
}

// emitTolerantUnmarshal 用没有方法的别名避免递归调用自身。
// 浅层同名的 RawMessage 会优先接收原始值，再按各字段的容错规则解码。
func (g *generator) emitTolerantUnmarshal(b *bytes.Buffer, gn string, fs []field, patch bool) {
	var tf []goField
	for _, f := range fs {
		if gf := g.goField(f, patch); tolerant(gf) {
			tf = append(tf, gf)
		}
	}
	if len(tf) == 0 {
		return
	}
	fmt.Fprintf(b, "// UnmarshalJSON decodes %s, tolerating invalid values where the schema\n// allows it (see decodeOrDefault and decodeItems).\n", gn)
	fmt.Fprintf(b, "func (x *%s) UnmarshalJSON(data []byte) error {\n", gn)
	fmt.Fprintf(b, "\ttype plain %s\n\tvar aux struct {\n\t\t*plain\n", gn)
	for _, gf := range tf {
		fmt.Fprintf(b, "\t\t%s json.RawMessage `json:%q`\n", gf.name, gf.f.json)
	}
	b.WriteString("\t}\n\taux.plain = (*plain)(x)\n\tif err := json.Unmarshal(data, &aux); err != nil {\n\t\treturn err\n\t}\n")
	for _, gf := range tf {
		raw := "aux." + gf.name
		dst := "&x." + gf.name
		where := fmt.Sprintf("%s.%s", gn, gf.f.json)
		fmt.Fprintf(b, "\tif %s != nil {\n", raw)
		switch {
		case skipInvalidItems(gf.f) && strings.HasPrefix(gf.typ, "Patch[[]"):
			elem := strings.TrimSuffix(strings.TrimPrefix(gf.typ, "Patch[[]"), "]")
			fmt.Fprintf(b, "\t\tif err := decodePatchItems[%s](%s, %s, %t); err != nil {\n\t\t\treturn fmt.Errorf(\"%s: %%w\", err)\n\t\t}\n", elem, raw, dst, defaultOnError(gf.f), where)
		case skipInvalidItems(gf.f) && strings.HasPrefix(gf.typ, "[]"):
			fmt.Fprintf(b, "\t\tif err := decodeSliceItems[%s](%s, %s, %t); err != nil {\n\t\t\treturn fmt.Errorf(\"%s: %%w\", err)\n\t\t}\n", gf.typ[2:], raw, dst, defaultOnError(gf.f), where)
		case skipInvalidItems(gf.f):
			g.fail("%s: skip-invalid-items on non-array type %s", where, gf.typ)
		default:
			fmt.Fprintf(b, "\t\tdecodeOrDefault(%s, %s)\n", raw, dst)
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func isStringEnum(d *object) bool {
	alts := d.arr("anyOf")
	if alts == nil {
		alts = d.arr("oneOf")
	}
	if len(alts) == 0 {
		return false
	}
	consts := 0
	for _, a := range alts {
		ao := a.(*object)
		if ao.str("type") != "string" {
			return false
		}
		if ao.has("const") {
			consts++
		}
	}
	return consts > 0
}

// enumValue 同时保留枚举值和上游说明。
type enumValue struct {
	val, desc string
}

func enumValues(d *object) []enumValue {
	alts := d.arr("anyOf")
	if alts == nil {
		alts = d.arr("oneOf")
	}
	var vals []enumValue
	for _, a := range alts {
		ao := a.(*object)
		if c, ok := ao.get("const").(string); ok {
			vals = append(vals, enumValue{c, ao.str("description")})
		}
	}
	return vals
}

func (g *generator) emitEnum(b *bytes.Buffer, gn, desc string, vals []enumValue) {
	doc := typeDoc(gn, desc)
	doc += "\n\nThe set is open: a value this SDK does not know is kept as is."
	writeDoc(b, "", doc)
	fmt.Fprintf(b, "type %s string\n\n", gn)
	b.WriteString("const (\n")
	for _, v := range vals {
		cn := gn + goName(v.val)
		if prev, dup := g.goNames[cn]; dup {
			g.fail("constant %s collides with %s", cn, prev)
		}
		g.goNames[cn] = gn
		writeDoc(b, "\t", v.desc)
		fmt.Fprintf(b, "\t%s %s = %q\n", cn, gn, v.val)
	}
	b.WriteString(")\n\n")
}

func (g *generator) emitStruct(b *bytes.Buffer, gn, desc string, fs []field, patch bool) {
	doc := typeDoc(gn, desc)
	if patch {
		doc += "\n\nIts optional fields are Patch values: an unset Patch leaves the stored value unchanged, a null one clears it."
	}
	writeDoc(b, "", doc)
	fmt.Fprintf(b, "type %s struct {\n", gn)
	// 把 _meta 放在最后，让读者先看到业务字段。
	var meta *field
	for i, f := range fs {
		if f.json == "_meta" {
			meta = &fs[i]
			continue
		}
		g.fieldDecl(b, f, patch)
	}
	if meta != nil {
		g.fieldDecl(b, *meta, patch)
	}
	b.WriteString("}\n\n")
	g.emitTolerantUnmarshal(b, gn, fs, patch)
}
