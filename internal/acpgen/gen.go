package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// The generator reads the schema generically, but a few shapes have no
// single best Go form. Those decisions live in the tables below, so that a
// schema upgrade that adds a new odd shape fails loudly instead of producing
// something surprising.

// skipDefs are not generated. The envelope types are what package jsonrpc
// models; Error and RequestId come from jsonrpc too (see errors.go).
var skipDefs = set(
	"AgentRequest", "AgentResponse", "AgentNotification",
	"ClientRequest", "ClientResponse", "ClientNotification",
	"ExtRequest", "ExtResponse", "ExtNotification",
	"RequestId", "Error", "ErrorCode", "ErrorData",
)

// manualDefs are unions without a discriminator field: their variants are
// told apart by shape. They are written by hand in unions_manual.go.
var manualDefs = set(
	"EmbeddedResourceResource", "MultiSelectItems",
	"SessionConfigSelectOptions", "ElicitationContentValue",
)

// flattenDefs are objects whose alternatives share almost everything. They
// become one struct holding the fields of every alternative, with the
// discriminator as an open enum. A union of near-empty variants would be
// harder to use for no gain in safety.
var flattenDefs = map[string]string{ // def -> Go name of the discriminator enum ("" if none)
	"IdleStateUpdate":               "StopReason",
	"CreateElicitationResponse":     "ElicitationAction",
	"SetSessionConfigOptionRequest": "SessionConfigValueType",
	"ElicitationFormMode":           "",
	"ElicitationUrlMode":            "",
}

// variantNames name union variants that cannot reuse their schema type's
// name, because the type serves several variants of one union.
var variantNames = map[string]string{
	"SessionUpdate/user_message_chunk":  "UserMessageChunk",
	"SessionUpdate/agent_message_chunk": "AgentMessageChunk",
	"SessionUpdate/agent_thought_chunk": "AgentThoughtChunk",
}

// refTypes map schema types to Go types defined outside the generated code.
var refTypes = map[string]string{
	"RequestId": "jsonrpc.ID",
	"Error":     "Error",
}

// methodNames override the Go method name derived from a params type.
var methodNames = map[string]string{
	"LoginAuthRequest":          "Login",
	"LogoutAuthRequest":         "Logout",
	"UpdateSessionNotification": "SessionUpdate",
}

// requiredMethods are the methods every Agent or Client must implement. Each
// other method gets an optional one-method interface.
var requiredMethods = map[string]map[string]bool{
	"agent":  set("initialize", "session/new", "session/prompt", "session/cancel"),
	"client": set("session/request_permission", "session/update"),
}

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

type generator struct {
	root       *object
	defs       *object
	meta       *object
	version    string // schema release, such as "2.0.0-beta.6"
	patchTypes map[string]bool
	absorbed   map[string]bool // defs emitted as a merged variant under their own name
	goNames    map[string]string
	errs       []string
}

func newGenerator(schema, meta any, version string) (*generator, error) {
	root, ok := schema.(*object)
	if !ok {
		return nil, fmt.Errorf("schema is not an object")
	}
	m, ok := meta.(*object)
	if !ok {
		return nil, fmt.Errorf("meta is not an object")
	}
	g := &generator{
		root:       root,
		defs:       root.obj("$defs"),
		meta:       m,
		version:    version,
		patchTypes: map[string]bool{},
		absorbed:   map[string]bool{},
		goNames:    map[string]string{},
	}
	if g.defs == nil {
		return nil, fmt.Errorf("schema has no $defs")
	}
	g.findPatchTypes()
	return g, nil
}

func (g *generator) fail(format string, args ...any) {
	g.errs = append(g.errs, fmt.Sprintf(format, args...))
}

// findPatchTypes collects the types the schema marks, through "x-state",
// as upserts of a stored entity: every optional field of such a type has
// patch semantics (omitted = unchanged, null = cleared).
func (g *generator) findPatchTypes() {
	consider := func(o *object) {
		for _, a := range o.obj("x-state").arr("session") {
			st, _ := a.(*object)
			if st.str("action") != "upsert" || st.has("value") {
				continue
			}
			if ref := refName(o); ref != "" {
				g.patchTypes[ref] = true
			}
		}
	}
	for _, k := range g.defs.keys {
		d := g.defs.obj(k)
		for _, b := range d.arr("anyOf") {
			if bo, ok := b.(*object); ok {
				consider(bo)
			}
		}
	}
}

// refName returns the name a schema node refers to, directly or through a
// one-element allOf.
func refName(s *object) string {
	if r := s.str("$ref"); r != "" {
		return strings.TrimPrefix(r, "#/$defs/")
	}
	if all := s.arr("allOf"); len(all) == 1 {
		if o, ok := all[0].(*object); ok {
			return refName(o)
		}
	}
	return ""
}

func (g *generator) typeName(def string) string {
	if t, ok := refTypes[def]; ok {
		return t
	}
	return goName(def)
}

// ---- type expressions ----

// typeExpr returns the Go type for a schema node and whether the node allows
// null.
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

// refLike reports whether a Go type already has a nil state, so an optional
// field of that type needs no pointer.
func refLike(t string) bool {
	return strings.HasPrefix(t, "[]") || strings.HasPrefix(t, "map[") ||
		t == "json.RawMessage" || t == "Meta" || t == "any" || t == "ElicitationContentValue"
}

type field struct {
	json     string
	schema   *object
	required bool
	typ      string // overrides the computed type when set
}

// goField is a struct field as it will be declared.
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

// Tolerant decoding. The schema marks fields whose bad values must not fail
// the whole message:
//
//   - x-deserialize-default-on-error: an invalid value decodes as the
//     field's default (the zero value; an unset Patch);
//   - x-deserialize-skip-invalid-items: invalid array items are dropped.
//
// x-deserialize-default-on-null needs no code: it marks optional arrays,
// which encoding/json already decodes from null as empty.

func defaultOnError(f field) bool { return f.schema.get("x-deserialize-default-on-error") == true }
func skipInvalidItems(f field) bool {
	return f.schema.get("x-deserialize-skip-invalid-items") == true
}

// tolerant reports whether a field needs the custom decoding: a field kept as
// raw JSON can never fail, so it needs none.
func tolerant(gf goField) bool {
	if gf.typ == "json.RawMessage" || gf.typ == "Patch[json.RawMessage]" {
		return false
	}
	return defaultOnError(gf.f) || skipInvalidItems(gf.f)
}

// hasTolerantFields reports whether a struct with these fields gets a
// generated UnmarshalJSON.
func (g *generator) hasTolerantFields(fs []field, patch bool) bool {
	for _, f := range fs {
		if tolerant(g.goField(f, patch)) {
			return true
		}
	}
	return false
}

// emitTolerantUnmarshal writes an UnmarshalJSON for struct gn. It decodes
// the struct through an alias type (which has no methods, so no recursion),
// with each tolerant field shadowed by a json.RawMessage of the same JSON
// name: encoding/json fills the shallowest field with a given name. Then it
// decodes each raw value by the field's rule.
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

func (g *generator) fields(d *object) []field {
	req := set(d.strs("required")...)
	var out []field
	props := d.obj("properties")
	if props == nil {
		return nil
	}
	for _, k := range props.keys {
		out = append(out, field{json: k, schema: props.obj(k), required: req[k]})
	}
	return out
}

// ---- unions ----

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

// discUnion analyses an anyOf whose branches carry a const discriminator.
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

// ---- classification and emission ----

type output struct {
	types, unions bytes.Buffer
}

func (g *generator) generate() (map[string][]byte, error) {
	var out output
	names := append([]string(nil), g.defs.keys...)
	sort.Strings(names)

	// First pass: analyse unions, so that absorbed defs are known.
	unions := map[string]*union{}
	for _, name := range names {
		if skipDefs[name] || manualDefs[name] {
			continue
		}
		if _, ok := flattenDefs[name]; ok {
			continue
		}
		d := g.defs.obj(name)
		if isStringEnum(d) {
			continue
		}
		if u := g.discUnion(name, d); u != nil {
			unions[name] = u
		} else if d.has("anyOf") || d.has("oneOf") {
			g.fail("%s: union shape not understood; add it to manualDefs or flattenDefs", name)
		}
	}

	for _, name := range names {
		if skipDefs[name] || manualDefs[name] {
			continue
		}
		if g.absorbed[name] {
			// Emitted as a union variant; only its enum, if any, goes here.
			if _, ok := flattenDefs[name]; ok {
				g.emitFlattenEnum(&out.types, name)
			}
			continue
		}
		d := g.defs.obj(name)
		gn := goName(name)
		if prev, dup := g.goNames[gn]; dup {
			g.fail("%s and %s both map to Go name %s", prev, name, gn)
		}
		g.goNames[gn] = name

		if _, ok := flattenDefs[name]; ok {
			g.emitFlatten(&out.types, name, d)
			continue
		}
		if u := unions[name]; u != nil {
			g.emitUnion(&out.unions, u, d)
			continue
		}
		switch {
		case isStringEnum(d):
			g.emitEnum(&out.types, gn, d.str("description"), enumValues(d))
		case d.str("type") == "string":
			writeDoc(&out.types, "", typeDoc(gn, d.str("description")))
			fmt.Fprintf(&out.types, "type %s string\n\n", gn)
		case d.str("type") == "integer":
			t, _ := g.typeExpr(d, "")
			writeDoc(&out.types, "", typeDoc(gn, d.str("description")))
			fmt.Fprintf(&out.types, "type %s %s\n\n", gn, t)
		case d.str("type") == "object":
			g.emitStruct(&out.types, gn, d.str("description"), g.fields(d), g.patchTypes[name])
		default:
			g.fail("%s: unsupported definition", name)
		}
	}

	methods, client, agent := g.emitMethods()

	if len(g.errs) > 0 {
		return nil, fmt.Errorf("generation failed:\n  %s", strings.Join(g.errs, "\n  "))
	}
	files := map[string][]byte{
		"types_gen.go":   out.types.Bytes(),
		"unions_gen.go":  out.unions.Bytes(),
		"methods_gen.go": methods,
		"client_gen.go":  client,
		"agent_gen.go":   agent,
	}
	for name, body := range files {
		src, err := g.file(body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		files[name] = src
	}
	return files, nil
}

func (g *generator) file(body []byte) ([]byte, error) {
	header := "// Code generated by internal/acpgen from ACP schema " + g.version + ". DO NOT EDIT.\n\npackage acp\n\n"
	used, err := usedPackages(header + string(body))
	if err != nil {
		return nil, err
	}
	var imports []string
	for _, imp := range []struct{ name, path string }{
		{"context", "context"},
		{"json", "encoding/json"},
		{"fmt", "fmt"},
		{"jsonrpc", "github.com/shqingda/acp-go/jsonrpc"},
	} {
		if used[imp.name] {
			imports = append(imports, strconv.Quote(imp.path))
		}
	}
	var b bytes.Buffer
	b.WriteString(header)
	if len(imports) > 0 {
		b.WriteString("import (\n\t" + strings.Join(imports, "\n\t") + "\n)\n\n")
	}
	b.Write(body)
	src, err := format.Source(b.Bytes())
	if err != nil {
		return nil, fmt.Errorf("%w\n%s", err, b.Bytes())
	}
	return src, nil
}

// usedPackages returns the package names that src refers to in qualified
// identifiers, such as json in json.RawMessage. Parsing, rather than
// searching the text, keeps doc comments from counting.
func usedPackages(src string) (map[string]bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "gen.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parsing generated code: %w", err)
	}
	used := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	return used, nil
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

// enumValue is one value of a string enum, with its schema description.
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
	// _meta goes last: it is the least interesting field to a reader.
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

type flattened struct {
	fields   []field
	enumName string
	discKey  string
	discVals []enumValue
	discDesc string // the discriminator field's description
}

// flatten computes one struct with the fields of the def and of all its
// alternatives. A field of an alternative is required only if every
// alternative requires it, and a field whose type differs between
// alternatives is kept as raw JSON.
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

// structFields returns the fields of an object def, flattened if needed.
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

// ---- docs ----

func typeDoc(gn, desc string) string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return gn + " is an ACP schema type."
	}
	if strings.HasPrefix(desc, gn+" ") {
		return desc
	}
	return gn + " — " + desc
}

func writeDoc(b *bytes.Buffer, indent, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			b.WriteString(indent + "//\n")
		} else {
			b.WriteString(indent + "// " + line + "\n")
		}
	}
}
