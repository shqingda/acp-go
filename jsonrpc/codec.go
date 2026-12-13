package jsonrpc

import (
	"bytes"
	"encoding/json"
	"log/slog"
)

// rawMessage 保留原始 ID。通知省略 ID，请求显式传 null 则需要报错。
type rawMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *Error          `json:"error"`
}

// decode 只校验消息外层。业务参数由具体方法解码，错误如何回复由连接决定。
// 调用方已跳过空行。缺少 ID 或显式 null 都返回零值 ID，原始值仍可区分两者。
func (m *rawMessage) decode(line []byte, log *slog.Logger) (ID, *Error) {
	line = bytes.TrimSpace(line)
	if line[0] == '[' {
		return ID{}, NewError(CodeInvalidRequest, "batch requests are not supported")
	}
	if err := json.Unmarshal(line, m); err != nil {
		log.Warn("jsonrpc: malformed message", "error", err)
		return ID{}, NewError(CodeParseError, "parse error")
	}
	if m.JSONRPC != "2.0" {
		return ID{}, NewError(CodeInvalidRequest, `"jsonrpc" must be "2.0"`)
	}
	var id ID
	if len(m.ID) > 0 && string(m.ID) != "null" {
		if err := json.Unmarshal(m.ID, &id); err != nil {
			return ID{}, NewError(CodeInvalidRequest, err.Error())
		}
	}
	return id, nil
}

// wireMessage 区分省略字段和显式写入 null，避免成功的空结果变成无效响应。
type wireMessage struct {
	ID     *ID
	Method string
	Params any
	Result any
	Error  *Error

	hasResult bool // write "result" even when Result is nil (as null)
	nullID    bool // write "id": null (error responses to unparseable input)
}

// encodeLine 在连接加写锁之前完成编码。JSON 字符串中的换行已转义。
func (m *wireMessage) encodeLine() ([]byte, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// MarshalJSON 按消息种类输出字段。
func (m *wireMessage) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0"`)
	writeMember := func(name string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.WriteString(`,"` + name + `":`)
		buf.Write(b)
		return nil
	}
	if m.ID != nil {
		if err := writeMember("id", m.ID); err != nil {
			return nil, err
		}
	} else if m.nullID {
		buf.WriteString(`,"id":null`)
	}
	if m.Method != "" {
		if err := writeMember("method", m.Method); err != nil {
			return nil, err
		}
		if m.Params != nil {
			if err := writeMember("params", m.Params); err != nil {
				return nil, err
			}
		}
	}
	if m.Error != nil {
		if err := writeMember("error", m.Error); err != nil {
			return nil, err
		}
	} else if m.hasResult {
		if err := writeMember("result", m.Result); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
