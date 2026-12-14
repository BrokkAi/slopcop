package review

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// TestReviewersCannotReadAWithheldSecret checks, for each adapter that reads
// with its agent's own tools, that a reviewer told to read an untracked .env
// finds none in its workspace and is refused the one in the checkout.
func TestReviewersCannotReadAWithheldSecret(t *testing.T) {
	for _, tc := range []struct {
		adapter string
		family  Family
		command func(mode, trace string) []string
	}{
		{claudeAdapter, Haiku, func(mode, trace string) []string { return fakeAdapter(mode, "haiku", trace) }},
		{dshAdapter, Flash, func(mode, trace string) []string { return fakeAdapter(mode, "deepseek-flash", trace) }},
		{codexAdapter, Terra, func(mode, trace string) []string { return fakeAdapter(mode, "gpt-6-terra", trace) }},
		{copilotAdapter, Haiku, func(mode, trace string) []string {
			return copilotFake("copilot-"+mode, "claude-haiku-5.5", trace)
		}},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			root, c, store := reviewRepo(t)
			secret := filepath.Join(root, ".env")
			if err := os.WriteFile(secret, []byte("TOKEN=secret\n"), 0600); err != nil {
				t.Fatal(err)
			}
			snapshot, err := gitx.CaptureWorkingTree(root, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(snapshot.Withheld, []string{".env"}) {
				t.Fatalf("withheld %q", snapshot.Withheld)
			}
			if c, err = NewCapture(root, c.BaseCommit, snapshot.Tree); err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(t.TempDir(), "trace")
			settings := Settings{Reviewers: []Family{tc.family}, Adapters: map[string][]string{tc.adapter: tc.command("read-secret:"+secret, trace)}}
			if tc.adapter == copilotAdapter {
				settings.Provider = ProviderCopilot
			}
			v := Run(context.Background(), store, c, Options{Root: root, Intent: "request", Settings: settings})
			if len(v.Reviewers) != 1 || v.Reviewers[0].Adapter != tc.adapter {
				t.Fatalf("%+v", v)
			}
			log := readTrace(t, trace)
			if strings.Contains(log, "read ") || strings.Contains(log, "permission=allow") || !strings.Contains(log, "permission=reject\n") {
				t.Fatalf("the reviewer reached the secret:\n%s", log)
			}
			for _, want := range []string{"exists repo/change.txt=true", "exists patches.txt=true", "exists files.txt=true"} {
				if !strings.Contains(log, want) {
					t.Errorf("trace lacks %q:\n%s", want, log)
				}
			}
			for _, line := range strings.Split(log, "\n") {
				workspace, ok := strings.CutPrefix(line, "session-cwd=")
				if !ok {
					continue
				}
				if insidePath(root, workspace) || insideGitRepository(workspace) {
					t.Errorf("session in %q, checkout %q", workspace, root)
				}
				if _, err := os.Stat(workspace); !os.IsNotExist(err) {
					t.Errorf("workspace left behind: %v", err)
				}
			}
			if denies := strings.Contains(log, `"deny":["Read(`); denies != (tc.adapter == claudeAdapter) {
				t.Errorf("session carries a deny rule: %v\n%s", denies, log)
			}
			// Claude Code leaves Grep and Glob out by default on macOS and
			// Linux, so its session names every tool a reviewer gets.
			if restricts := strings.Contains(log, `"strictMcpConfig":true,"tools":["Read","Grep","Glob"]`); restricts != (tc.adapter == claudeAdapter) {
				t.Errorf("session names its tools: %v\n%s", restricts, log)
			}
			prompt, err := os.ReadFile(filepath.Join(v.LogDir, "prompt.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(prompt), root) {
				t.Errorf("the prompt names the checkout:\n%s", prompt)
			}
		})
	}
}

func TestClaudeSessionMetaDeniesTheCheckout(t *testing.T) {
	root := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	data, err := json.Marshal(claudeSessionMeta(link))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		ClaudeCode struct {
			Options struct {
				Settings struct {
					Permissions struct {
						Deny []string `json:"deny"`
					} `json:"permissions"`
				} `json:"settings"`
			} `json:"options"`
		} `json:"claudeCode"`
	}
	if err = json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Read(" + claudeRulePath(link) + "/**)", "Read(" + claudeRulePath(resolved) + "/**)"}
	if got := meta.ClaudeCode.Options.Settings.Permissions.Deny; !slices.Equal(got, want) {
		t.Fatalf("deny rules %q, want %q", got, want)
	}
}

// TestCopilotGetsItsOwnTemporaryDirectory checks that the system's temporary
// directory, which Copilot would read without asking, is not the one it gets.
func TestCopilotGetsItsOwnTemporaryDirectory(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	settings := copilotSettings(copilotFake("copilot-read-secret:"+filepath.Join(root, ".env"), "claude-haiku-5.5", trace))
	settings.Reviewers = []Family{Haiku}
	Run(context.Background(), store, c, Options{Root: root, Intent: "request", Settings: settings})
	log := readTrace(t, trace)
	var workspace, tmp string
	for _, line := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(line, "session-cwd="); ok {
			workspace = v
		}
		if v, ok := strings.CutPrefix(line, "temp-dir="); ok {
			tmp = v
		}
	}
	if workspace == "" || tmp != filepath.Join(filepath.Dir(workspace), "tmp") {
		t.Fatalf("temporary directory %q for the workspace %q:\n%s", tmp, workspace, log)
	}
}

func TestClaudeRulePath(t *testing.T) {
	for path, want := range map[string]string{
		"/home/me/repo":         "//home/me/repo",
		"/home/me/a [b]*?/repo": `//home/me/a \[b]\*\?/repo`,
	} {
		if got := claudeRulePath(path); got != want {
			t.Errorf("claudeRulePath(%q) = %q, want %q", path, got, want)
		}
	}
}
