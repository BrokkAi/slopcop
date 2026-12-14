package review

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

// fenceFixture is a repository, a patch directory and a private directory
// beside them, with links from the repository out to the private one.
func fenceFixture(t *testing.T) (repo, patches, private string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, patches, private = filepath.Join(base, "repo"), filepath.Join(base, "patches"), filepath.Join(base, "home", ".aws")
	for _, d := range []string{filepath.Join(repo, "src"), patches, private} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(repo, "src", "main.go"), filepath.Join(repo, ".env"), filepath.Join(patches, "patches.txt"), filepath.Join(private, "credentials")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo, patches, private
}

// linkOutOfRepo adds links from the repository to the private directory.
func linkOutOfRepo(t *testing.T, repo, private string) {
	t.Helper()
	if err := os.Symlink(filepath.Join(private, "credentials"), filepath.Join(repo, "creds")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(repo, "src", "aws")); err != nil {
		t.Fatal(err)
	}
}

func readCall(kind acp.ToolKind, input map[string]any, locations ...string) acp.ToolCallUpdate {
	call := acp.ToolCallUpdate{Kind: &kind, RawInput: input}
	for _, l := range locations {
		call.Locations = append(call.Locations, acp.ToolCallLocation{Path: l})
	}
	return call
}

func TestReadFence(t *testing.T) {
	repo, patches, private := fenceFixture(t)
	fence := newReadFence(repo, patches)
	inside := []acp.ToolCallUpdate{
		readCall(acp.ToolKindRead, map[string]any{"file_path": filepath.Join(repo, "src", "main.go")}),
		readCall(acp.ToolKindRead, map[string]any{"path": "src/main.go"}),
		readCall(acp.ToolKindRead, map[string]any{"path": ".env"}),
		readCall(acp.ToolKindRead, nil, filepath.Join(patches, "patches.txt")),
		readCall(acp.ToolKindRead, map[string]any{"path": "src/missing.go"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "TODO"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": `func \w+\(`}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "api/v1/users"}),
		// A route that looks like an absolute path names nothing on disk.
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "/api/users", "path": "src"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "/api/.*", "path": "src"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "TODO", "path": "src"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": filepath.Join(repo, "**", "*.go")}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "src/../src/*.go"}),
		readCall(acp.ToolKindSearch, map[string]any{"paths": []any{"src", patches}}),
	}
	for _, call := range inside {
		if got := fence.outside(call, ""); got != "" {
			t.Errorf("refused %+v: %s", call.RawInput, got)
		}
	}
	outside := []acp.ToolCallUpdate{
		readCall(acp.ToolKindRead, map[string]any{"file_path": filepath.Join(private, "credentials")}),
		readCall(acp.ToolKindRead, map[string]any{"path": "../home/.aws/credentials"}),
		readCall(acp.ToolKindRead, map[string]any{"file_path": "~/.aws/credentials"}),
		readCall(acp.ToolKindRead, nil, "/etc/passwd"),
		readCall(acp.ToolKindRead, map[string]any{"path": "src/main.go"}, filepath.Join(private, "credentials")),
		readCall(acp.ToolKindRead, map[string]any{}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "secret", "path": filepath.Dir(repo)}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": filepath.Join(private, "*")}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "../home/.aws/*"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "src/../../home/**"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "*/../../home/.aws/*"}),
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "src/**/../../../home/*", "path": "."}),
		// A glob read from the directory the search names.
		readCall(acp.ToolKindSearch, map[string]any{"pattern": "../../home/.aws/*", "path": "src"}),
		readCall(acp.ToolKindSearch, map[string]any{"paths": []any{"src", private}}),
	}
	if runtime.GOOS != "windows" {
		linkOutOfRepo(t, repo, private)
		outside = append(outside,
			// A link in the repository resolves outside it.
			readCall(acp.ToolKindRead, map[string]any{"path": "creds"}),
			readCall(acp.ToolKindRead, map[string]any{"path": "src/aws/credentials"}),
			readCall(acp.ToolKindRead, map[string]any{"path": "src/aws/not-yet"}),
			// A relative glob through a link out of the tree, and a
			// wildcard or recursive search that could pass through one.
			readCall(acp.ToolKindSearch, map[string]any{"pattern": "src/aws/*"}),
			readCall(acp.ToolKindSearch, map[string]any{"pattern": "*/aws/credentials"}),
			readCall(acp.ToolKindSearch, map[string]any{"pattern": "TODO", "path": "src"}),
			readCall(acp.ToolKindSearch, map[string]any{"pattern": "TODO"}),
			// Cleaned as written this is src/.aws/credentials, but the
			// adapter follows src/aws first, then goes up from where it leads.
			readCall(acp.ToolKindRead, map[string]any{"path": "src/aws/../.aws/credentials"}),
		)
	}
	for _, call := range outside {
		if got := fence.outside(call, ""); got == "" {
			t.Errorf("allowed %+v %+v", call.RawInput, call.Locations)
		}
	}
}

func TestRequestPermissionRefusesReadsOutsideTheFence(t *testing.T) {
	repo, patches, private := fenceFixture(t)
	options := []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "allow"}, {Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}
	title := "Read credentials"
	read := acp.ToolKindRead
	c := &reviewClient{fence: newReadFence(repo, patches)}
	got, err := c.RequestPermission(context.Background(), acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{Kind: &read, Title: &title, RawInput: map[string]any{"file_path": filepath.Join(private, "credentials")}}, Options: options})
	if err != nil || got.Outcome.Selected == nil || got.Outcome.Selected.OptionId != "reject" {
		t.Fatalf("outside read: %+v %v", got, err)
	}
	if !strings.Contains(c.deniedEdit, "outside the reviewed tree") || !strings.Contains(c.deniedEdit, "credentials") {
		t.Fatalf("note = %q", c.deniedEdit)
	}
	c = &reviewClient{fence: newReadFence(repo, patches)}
	got, err = c.RequestPermission(context.Background(), acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{Kind: &read, Title: &title, RawInput: map[string]any{"file_path": filepath.Join(patches, "patches.txt")}}, Options: options})
	if err != nil || got.Outcome.Selected == nil || got.Outcome.Selected.OptionId != "allow" || c.deniedEdit != "" {
		t.Fatalf("patch read: %+v %v %q", got, err, c.deniedEdit)
	}
	// Thinking names no path and is never fenced.
	think := acp.ToolKindThink
	got, err = c.RequestPermission(context.Background(), acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{Kind: &think}, Options: options})
	if err != nil || got.Outcome.Selected == nil || got.Outcome.Selected.OptionId != "allow" {
		t.Fatalf("think: %+v %v", got, err)
	}
}

func TestWithoutInstallScripts(t *testing.T) {
	env := withoutInstallScripts([]string{"PATH=/bin", "NPM_CONFIG_IGNORE_SCRIPTS=false", "npm_config_ignore_scripts=", "HOME=/h"})
	if want := []string{"PATH=/bin", "HOME=/h", "npm_config_ignore_scripts=true"}; !slices.Equal(env, want) {
		t.Fatalf("env = %q, want %q", env, want)
	}
}

// TestReadFenceFollowsInsideLinks checks that a search is refused when a link
// inside the tree leads to a directory holding a link out of it.
func TestReadFenceFollowsInsideLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	repo, patches, private := fenceFixture(t)
	if err := os.MkdirAll(filepath.Join(repo, "context"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "context"), filepath.Join(repo, "src", "link")); err != nil {
		t.Fatal(err)
	}
	fence := newReadFence(repo, patches)
	scoped := readCall(acp.ToolKindSearch, map[string]any{"pattern": "*", "path": "src"})
	if got := fence.outside(scoped, ""); got != "" {
		t.Fatalf("refused a search with only inside links: %s", got)
	}
	if err := os.Symlink(private, filepath.Join(repo, "context", "aws")); err != nil {
		t.Fatal(err)
	}
	if got := fence.outside(scoped, ""); got == "" {
		t.Fatal("allowed a search through src/link to context/aws, which leads out")
	}
}

// TestReadFenceTellsGrepFromGlob checks that a path in a pattern counts for a
// glob and for an unnamed tool, and not for a grep, whose own paths still do.
func TestReadFenceTellsGrepFromGlob(t *testing.T) {
	repo, patches, private := fenceFixture(t)
	fence := newReadFence(repo, patches)
	pattern := readCall(acp.ToolKindSearch, map[string]any{"path": "src", "pattern": filepath.Join(private, "credentials")})
	if got := fence.outside(pattern, "Grep"); got != "" {
		t.Errorf("refused a grep for an existing path: %s", got)
	}
	for _, tool := range []string{"Glob", "", "mcp__files__Grep"} {
		if fence.outside(pattern, tool) == "" {
			t.Errorf("allowed tool %q a pattern outside the tree", tool)
		}
	}
	for _, input := range []map[string]any{
		{"path": private, "pattern": "TODO"},
		{"paths": []any{"src", private}, "pattern": "TODO"},
	} {
		if fence.outside(readCall(acp.ToolKindSearch, input), "Grep") == "" {
			t.Errorf("allowed a grep of %+v", input)
		}
	}
	if runtime.GOOS != "windows" {
		linkOutOfRepo(t, repo, private)
		if fence.outside(pattern, "Grep") == "" {
			t.Error("allowed a grep of a directory holding a link out of the tree")
		}
	}
}

// TestRecordedSearchPermissions replays what the pinned adapters sent for a
// grep and a glob, as TestRecordSearchPermissions recorded it.
func TestRecordedSearchPermissions(t *testing.T) {
	for _, tc := range []struct {
		adapter string
		// want is the reply to each permission request, in order.
		want []string
	}{
		// A grep for a path outside the tree in the patches, a grep of a
		// directory outside, then two globs that name one. Claude asks
		// nothing for a search inside the repository.
		{"claude", []string{"allow-once", "reject", "reject", "reject"}},
		// Copilot asks for the path alone, not the pattern: the patches,
		// then a directory outside.
		{"copilot", []string{"allow_once", "reject_once"}},
		// dsh confines its own searches and never asks about one.
		{"dsh", nil},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			repo, patches, _ := fenceFixture(t)
			data, err := os.ReadFile(filepath.Join("testdata", tc.adapter+"-permissions.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			base, err := json.Marshal(filepath.Dir(repo))
			if err != nil {
				t.Fatal(err)
			}
			data = bytes.ReplaceAll(data, []byte("/work"), bytes.Trim(base, `"`))
			c := &reviewClient{fence: newReadFence(repo, patches), tools: &toolNames{}}
			var got []string
			searches := 0
			for _, line := range bytes.SplitAfter(data, []byte("\n")) {
				if len(line) == 0 {
					continue
				}
				if _, err := c.tools.Write(line); err != nil {
					t.Fatal(err)
				}
				var m struct {
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if err := json.Unmarshal(line, &m); err != nil {
					t.Fatal(err)
				}
				if m.Method != acp.ClientMethodSessionRequestPermission {
					searches++
					continue
				}
				var p acp.RequestPermissionRequest
				if err := json.Unmarshal(m.Params, &p); err != nil {
					t.Fatal(err)
				}
				r, err := c.RequestPermission(context.Background(), p)
				if err != nil || r.Outcome.Selected == nil {
					t.Fatalf("%+v %v", r, err)
				}
				got = append(got, string(r.Outcome.Selected.OptionId))
			}
			if searches == 0 || !slices.Equal(got, tc.want) {
				t.Fatalf("%d searches, replies %q, want %q", searches, got, tc.want)
			}
		})
	}
}

// TestSearchPermissionOverTheConnection checks that the tool's name reaches
// the fence from an adapter's stream.
func TestSearchPermissionOverTheConnection(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	v := Run(context.Background(), store, c, Options{Root: root, Settings: Settings{Reviewers: []Family{Haiku}, Adapters: map[string][]string{"claude": fakeAdapter("search-permission", "haiku", trace)}}})
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("%v: %+v", err, v)
	}
	if got := string(data); !strings.Contains(got, "Grep=allow\n") || !strings.Contains(got, "Glob=reject\n") {
		t.Fatalf("trace = %s\n%+v", got, v)
	}
}

// TestToolNamesReadsSplitAndLongLines checks that a request is named however
// its bytes arrive, and that one too long to read does not swallow the next.
func TestToolNamesReadsSplitAndLongLines(t *testing.T) {
	request := func(id, name, pad string) string {
		return `{"method":"session/request_permission","params":{"toolCall":{"toolCallId":"` + id + `","name":"` + name + `","title":"` + pad + `"}}}` + "\n"
	}
	names := &toolNames{}
	stream := request("long", "Grep", strings.Repeat("x", toolNameMaxLine)) + request("a", "Grep", "") + request("b", "Glob", "") + request("c", "", "")
	for part := range slices.Chunk([]byte(stream), 1000) {
		if n, err := names.Write(part); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	for id, want := range map[acp.ToolCallId]string{"long": "", "a": "Grep", "b": "Glob", "c": "", "unknown": ""} {
		if got := names.of(acp.ToolCallUpdate{ToolCallId: id}); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}
