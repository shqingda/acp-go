package main

import (
	"fmt"
	"strings"
)

// skipDefs 由 jsonrpc 或手写代码提供，避免重复生成协议外层、错误和请求 ID。
var skipDefs = set(
	"AgentRequest", "AgentResponse", "AgentNotification",
	"ClientRequest", "ClientResponse", "ClientNotification",
	"ExtRequest", "ExtResponse", "ExtNotification",
	"RequestId", "Error", "ErrorCode", "ErrorData",
)

// manualDefs 没有判别字段，按数据形状区分分支，见 unions_manual.go。
var manualDefs = set(
	"EmbeddedResourceResource", "MultiSelectItems",
	"SessionConfigSelectOptions", "ElicitationContentValue",
)

// refTypes map schema types to Go types defined outside the generated code.
var refTypes = map[string]string{
	"RequestId": "jsonrpc.ID",
	"Error":     "Error",
}

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// generator 保存一次生成共享的 Schema 和分析结果。遇到无法识别的结构时汇总错误，避免猜测类型。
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

// findPatchTypes 从 x-state 找出按字段更新的对象。只有这些对象的可选字段需要区分缺失和 null。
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

// refName 同时识别直接引用和只有一个元素的 allOf 包装。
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

type field struct {
	json     string
	schema   *object
	required bool
	typ      string // overrides the computed type when set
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
