package review

import (
	"bytes"
	"encoding/json"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// claudeGrep is Claude Code's content search, whose pattern is a regular
// expression and never a path. Its Glob is the one that names files.
const claudeGrep = "Grep"

// toolNameMaxLine is the longest permission request whose tool is read; a
// longer one is left unnamed.
const toolNameMaxLine = 1 << 20

// toolNames reads the tool each permission request is for from the adapter's
// raw messages: Claude's adapter names it in a field the ACP SDK drops. It
// sees a request before the SDK handles it, so the name is always there in
// time. An earlier tool_call update names the tool too, but the SDK handles
// updates and requests concurrently.
type toolNames struct {
	mu   sync.Mutex
	line []byte
	// long is set while the rest of a line over toolNameMaxLine goes by.
	long  bool
	names map[acp.ToolCallId]string
}

// Write reads the adapter's output as it arrives, one JSON-RPC message per
// line. It never fails, so it cannot disturb the connection it watches.
func (t *toolNames) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rest := p
	for len(rest) > 0 {
		chunk, after, ended := bytes.Cut(rest, []byte("\n"))
		if t.long = t.long || len(t.line)+len(chunk) > toolNameMaxLine; !t.long {
			t.line = append(t.line, chunk...)
		}
		if !ended {
			break
		}
		if !t.long {
			t.read(t.line)
		}
		t.line, t.long = t.line[:0], false
		rest = after
	}
	return len(p), nil
}

// read records the tool one message asks permission for.
func (t *toolNames) read(line []byte) {
	if !bytes.Contains(line, []byte("request_permission")) {
		return
	}
	var m struct {
		Method string `json:"method"`
		Params struct {
			ToolCall struct {
				ID   acp.ToolCallId `json:"toolCallId"`
				Name string         `json:"name"`
				Meta struct {
					ClaudeCode struct {
						ToolName string `json:"toolName"`
					} `json:"claudeCode"`
				} `json:"_meta"`
			} `json:"toolCall"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &m) != nil || m.Method != acp.ClientMethodSessionRequestPermission {
		return
	}
	call := m.Params.ToolCall
	// A subagent's or an MCP server's tool is named in _meta as well.
	name := call.Meta.ClaudeCode.ToolName
	if name == "" {
		name = call.Name
	}
	if t.names == nil {
		t.names = map[acp.ToolCallId]string{}
	}
	t.names[call.ID] = name
}

// of returns the tool a permission request is for, or "" when its adapter
// did not say.
func (t *toolNames) of(call acp.ToolCallUpdate) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.names[call.ToolCallId]
}
