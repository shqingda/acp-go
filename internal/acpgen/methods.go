package main

import (
	"bytes"
	"fmt"
	"strings"
)

// methodNames 覆盖从参数类型推导出的 Go 方法名。
var methodNames = map[string]string{
	"LoginAuthRequest":          "Login",
	"LogoutAuthRequest":         "Logout",
	"UpdateSessionNotification": "SessionUpdate",
}

// requiredMethods 只列出每一端必须实现的方法，其余方法各自生成可选接口。
var requiredMethods = map[string]map[string]bool{
	"agent":  set("initialize", "session/new", "session/prompt", "session/cancel"),
	"client": set("session/request_permission", "session/update"),
}

type method struct {
	side     string // "agent" (the agent handles it) or "client"
	wire     string // "session/prompt"
	constant string // "MethodSessionPrompt"
	params   string // schema name of the params type
	result   string // schema name of the result type; "" for notifications
	goMethod string // "Prompt"
	required bool   // every handler must implement it
	optional bool   // params may be omitted on the wire
	doc      string
}

func (m *method) notification() bool { return m.result == "" }

// handlerIface 返回该方法的可选接口名。
func (m *method) handlerIface() string { return m.goMethod + "Handler" }

func (g *generator) methods() []*method {
	// Constant names come from meta.json, which names every method.
	constNames := map[string]string{}
	for _, group := range []string{"agentMethods", "clientMethods"} {
		o := g.meta.obj(group)
		for _, k := range o.keys {
			constNames[o.str(k)] = "Method" + goName(k)
		}
	}
	optionalParams := g.optionalParams()

	var out []*method
	xm := g.root.obj("x-methods")
	for _, side := range []string{"agent", "client"} {
		o := xm.obj(side)
		for _, wire := range o.keys {
			e := o.obj(wire)
			m := &method{side: side, wire: wire, constant: constNames[wire]}
			if m.constant == "" {
				g.fail("method %s is not in meta.json", wire)
				continue
			}
			if r := e.str("request"); r != "" {
				m.params = strings.TrimPrefix(r, "#/$defs/")
				m.result = strings.TrimPrefix(e.str("result"), "#/$defs/")
			} else {
				m.params = strings.TrimPrefix(e.str("notification"), "#/$defs/")
			}
			m.goMethod = methodNames[m.params]
			if m.goMethod == "" {
				m.goMethod = strings.TrimSuffix(strings.TrimSuffix(goName(m.params), "Request"), "Notification")
			}
			m.required = requiredMethods[side][wire]
			m.optional = optionalParams[wire]
			m.doc = g.defs.obj(m.params).str("description")
			out = append(out, m)
		}
	}
	return out
}

// optionalParams 查找消息规则中允许省略 params 的方法。
func (g *generator) optionalParams() map[string]bool {
	out := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case *object:
			if p := t.obj("properties"); p != nil {
				if c, ok := p.obj("method").get("const").(string); ok && p.has("params") {
					if !set(t.strs("required")...)["params"] {
						out[c] = true
					}
				}
			}
			for _, k := range t.keys {
				walk(t.vals[k])
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(g.root.get("allOf"))
	return out
}

func (g *generator) emitMethods() (methods, client, agent []byte) {
	ms := g.methods()
	var mb, cb, ab bytes.Buffer

	fmt.Fprintf(&mb, "// SchemaVersion is the ACP schema release this package was generated from.\nconst SchemaVersion = %q\n\n", g.version)
	for _, side := range []string{"agent", "client"} {
		if side == "agent" {
			mb.WriteString("// Methods that the Agent handles.\nconst (\n")
		} else {
			mb.WriteString("// Methods that the Client handles.\nconst (\n")
		}
		for _, m := range ms {
			if m.side == side {
				fmt.Fprintf(&mb, "\t%s = %q\n", m.constant, m.wire)
			}
		}
		mb.WriteString(")\n\n")
	}

	// The side that handles a method declares the interfaces; the other
	// side's connection gets the method that sends it.
	g.emitSide(&ab, &cb, ms, "agent", "Agent", "ClientConn")
	g.emitSide(&cb, &ab, ms, "client", "Client", "AgentConn")
	return mb.Bytes(), cb.Bytes(), ab.Bytes()
}

// emitSide 为接收端生成处理接口与分发逻辑，同时为另一端生成调用方法。
func (g *generator) emitSide(handler, caller *bytes.Buffer, ms []*method, side, iface, callerConn string) {
	var mine []*method
	for _, m := range ms {
		if m.side == side {
			mine = append(mine, m)
		}
	}

	sig := func(m *method) string {
		if m.notification() {
			return fmt.Sprintf("%s(ctx context.Context, params *%s) error", m.goMethod, goName(m.params))
		}
		return fmt.Sprintf("%s(ctx context.Context, params *%s) (*%s, error)", m.goMethod, goName(m.params), goName(m.result))
	}

	// Required interface.
	fmt.Fprintf(handler, "// %s is the set of methods every ACP %s implements.\n", iface, strings.ToLower(iface))
	fmt.Fprintf(handler, "//\n// Each other %s method has its own optional interface, such as %s.\n", strings.ToLower(iface), firstOptional(mine))
	fmt.Fprintf(handler, "// The connection checks for them with a type assertion and answers a\n// method whose interface is not implemented with -32601 (method not found).\n")
	fmt.Fprintf(handler, "type %s interface {\n", iface)
	for _, m := range mine {
		if m.required {
			writeDoc(handler, "\t", methodDoc(m))
			fmt.Fprintf(handler, "\t%s\n", sig(m))
		}
	}
	handler.WriteString("}\n\n")

	// Optional interfaces.
	for _, m := range mine {
		if m.required {
			continue
		}
		fmt.Fprintf(handler, "// %s is implemented by a%s %s that supports %q.\n", m.handlerIface(), article(iface), iface, m.wire)
		fmt.Fprintf(handler, "type %s interface {\n", m.handlerIface())
		writeDoc(handler, "\t", methodDoc(m))
		fmt.Fprintf(handler, "\t%s\n}\n\n", sig(m))
	}

	// Dispatcher.
	fmt.Fprintf(handler, "func dispatch%s(ctx context.Context, h %s, method string, params json.RawMessage) (any, error) {\n\tswitch method {\n", iface, iface)
	for _, m := range mine {
		fmt.Fprintf(handler, "\tcase %s:\n", m.constant)
		recv := "h"
		if !m.required {
			fmt.Fprintf(handler, "\t\tx, ok := h.(%s)\n\t\tif !ok {\n\t\t\treturn nil, NewMethodNotFound(method)\n\t\t}\n", m.handlerIface())
			recv = "x"
		}
		fmt.Fprintf(handler, "\t\tvar p %s\n\t\tif err := decodeParams(params, &p, %t); err != nil {\n\t\t\treturn nil, err\n\t\t}\n", goName(m.params), m.optional)
		if m.notification() {
			fmt.Fprintf(handler, "\t\treturn nil, %s.%s(ctx, &p)\n", recv, m.goMethod)
		} else {
			fmt.Fprintf(handler, "\t\treturn %s.%s(ctx, &p)\n", recv, m.goMethod)
		}
	}
	handler.WriteString("\t}\n\treturn dispatchExtension(ctx, h, method, params)\n}\n\n")

	// Sending side.
	for _, m := range mine {
		writeDoc(caller, "", fmt.Sprintf("%s sends %q to the %s.\n\n%s", m.goMethod, m.wire, strings.ToLower(iface), m.doc))
		if m.notification() {
			fmt.Fprintf(caller, "func (c *%s) %s(ctx context.Context, params *%s) error {\n", callerConn, m.goMethod, goName(m.params))
			fmt.Fprintf(caller, "\tif params == nil {\n\t\tparams = &%s{}\n\t}\n", goName(m.params))
			fmt.Fprintf(caller, "\treturn c.rpc.Notify(ctx, %s, params)\n}\n\n", m.constant)
			continue
		}
		fmt.Fprintf(caller, "func (c *%s) %s(ctx context.Context, params *%s) (*%s, error) {\n", callerConn, m.goMethod, goName(m.params), goName(m.result))
		fmt.Fprintf(caller, "\tif params == nil {\n\t\tparams = &%s{}\n\t}\n", goName(m.params))
		fmt.Fprintf(caller, "\tvar result %s\n\tif err := c.rpc.Call(ctx, %s, params, &result); err != nil {\n\t\treturn nil, err\n\t}\n\treturn &result, nil\n}\n\n", goName(m.result), m.constant)
	}
}

func methodDoc(m *method) string {
	kind := "request"
	if m.notification() {
		kind = "notification"
	}
	return fmt.Sprintf("%s handles the %q %s.", m.goMethod, m.wire, kind)
}

func firstOptional(ms []*method) string {
	for _, m := range ms {
		if !m.required {
			return m.handlerIface()
		}
	}
	return "none"
}

func article(s string) string {
	if strings.ContainsRune("AEIOU", rune(s[0])) {
		return "n"
	}
	return ""
}
