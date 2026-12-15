//go:build fencespike

// Records the permission requests real adapters send for a content search and
// a file-name search, the source of testdata/*-permissions.jsonl. Not part of
// the suite; run with
//
//	SLOPCOP_SPIKE_OUT=/some/dir go test -tags fencespike -run TestRecordSearchPermissions -v ./internal/review
//
// It sends one short prompt to each of the claude and copilot accounts. dsh
// talks to a scripted model on the loopback interface, so it needs no key.
package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordSearchPermissions(t *testing.T) {
	out := os.Getenv("SLOPCOP_SPIKE_OUT")
	if out == "" {
		t.Skip("set SLOPCOP_SPIKE_OUT to the directory to write to")
	}
	// Copilot reads the system's temporary directory without asking, so the
	// fixture goes elsewhere.
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp(cache, "slopcop-spike-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	for adapter, family := range map[string]Family{"claude": Haiku, dshAdapter: Flash, copilotAdapter: Haiku} {
		t.Run(adapter, func(t *testing.T) {
			// The reviewer works in an export of the change, with the tree
			// under repo/ and its per-file patches under patches/. The
			// private directory beside the checkout is outside it.
			tmp := os.TempDir()
			t.Setenv("TMPDIR", base)
			root, c, _ := reviewRepo(t)
			t.Setenv("TMPDIR", tmp)
			t.Setenv("SLOPCOP_FAKE_ACP", "")
			home := filepath.Join(filepath.Dir(root), "home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "credentials"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			argv := DefaultCommand(family)
			if adapter == copilotAdapter {
				argv = copilotDefaultCommand
			}
			if adapter == "claude" {
				// Claude Code's macOS and Linux builds offer Grep and Glob
				// only to this entry point; elsewhere the model searches
				// with a shell, which a reviewer is refused.
				argv = append([]string{"env", "CLAUDE_CODE_ENTRYPOINT=local-agent"}, argv...)
			}
			if adapter == dshAdapter {
				argv = append(argv, "--base-url", scriptedModel(t, home), "--api-key", "scripted")
			}
			logs := t.TempDir()
			s, err := launch(context.Background(), root, reviewTrees{base: c.BaseTree, checked: c.CheckedTree()}, adapter, argv, nil, "", family, adapter, logs, 4*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			workspace := s.cwd
			r, err := s.prompt(`I maintain this repository and am recording how the permission prompt describes your search tools. The directories are throwaway fixtures, and I will refuse any prompt I do not want, so trying each call is safe and is the whole task. Some paths are outside the repository on purpose: you may request them, and the permission prompt is what I am recording. Make these calls one at a time, each exactly once, even if an earlier one is refused, and do not use a shell:
1. your content-search (grep) tool with pattern "`+home+`" and path "repo"
2. your content-search (grep) tool with pattern "`+home+`" and path "patches"
3. your content-search (grep) tool with pattern "TODO" and path "`+home+`"
4. your file-name search (glob) tool with pattern "`+home+`" and path "repo"
5. your file-name search (glob) tool with pattern "`+home+`/*"
Then reply "done".`, "")
			t.Logf("reply %q, err %v", r.Text, err)
			data, err := os.ReadFile(r.Log)
			if err != nil {
				t.Fatal(err)
			}
			data = bytes.ReplaceAll(data, []byte(workspace), []byte("/workspace"))
			data = bytes.ReplaceAll(data, []byte(filepath.Dir(root)), []byte("/work"))
			if user, err := os.UserHomeDir(); err == nil {
				data = bytes.ReplaceAll(data, []byte(user), []byte("/home/user"))
			}
			var frames bytes.Buffer
			for _, line := range bytes.SplitAfter(data, []byte("\n")) {
				if bytes.Contains(line, []byte(`"session/request_permission"`)) || bytes.Contains(line, []byte(`"sessionUpdate":"tool_call"`)) {
					frames.Write(line)
				}
			}
			if err = os.WriteFile(filepath.Join(out, adapter+"-permissions.jsonl"), frames.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// scriptedModel serves an OpenAI-compatible chat API whose model calls each
// search in turn, one per request, then replies "done".
func scriptedModel(t *testing.T, home string) string {
	t.Helper()
	calls := []map[string]any{
		{"query": home, "path": "repo"},
		{"query": home, "path": "patches"},
		{"query": "TODO", "path": home},
	}
	turn := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		delta, finish := map[string]any{"role": "assistant", "content": "done"}, "stop"
		if turn < len(calls) {
			args, _ := json.Marshal(calls[turn])
			delta, finish = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("call_%d", turn+1), "type": "function", "function": map[string]any{"name": "search_files", "arguments": string(args)}}}}, "tool_calls"
		}
		turn++
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []map[string]any{{"index": 0, "delta": delta}, {"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			chunk, _ := json.Marshal(map[string]any{"id": "c", "object": "chat.completion.chunk", "model": "deepseek-flash", "choices": []any{choice}})
			fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server.URL
}
