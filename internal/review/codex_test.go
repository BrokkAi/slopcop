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

func TestCodexDeniedReads(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, checkout, workspace := filepath.Join(base, "home"), filepath.Join(base, "checkout"), filepath.Join(base, "tmp", "x", "workspace")
	for _, d := range []string{home, checkout, workspace} {
		if err = os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "home-link")
	if err = os.Symlink(home, link); err != nil {
		t.Skip(err)
	}
	got, err := codexDeniedReads(workspace, []string{link, checkout, "", "relative"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{link, home, checkout}; !slices.Equal(got, want) {
		t.Fatalf("denied %v, want %v", got, want)
	}
	// A temporary directory inside the home would deny the workspace too.
	inside := filepath.Join(home, "tmp", "workspace")
	if _, err = codexDeniedReads(inside, []string{link}); err == nil || !strings.Contains(err.Error(), "TMPDIR") {
		t.Fatalf("workspace inside a denied root: %v", err)
	}
}

func TestCodexEnvironment(t *testing.T) {
	env := codexEnvironment([]string{"PATH=/bin", `CODEX_CONFIG={"model_reasoning_summary":"none","sandbox_mode":"danger-full-access","permissions":{"mine":{}}}`}, []string{"/home/me", "/repo"})
	var raw string
	for _, v := range env {
		if value, ok := strings.CutPrefix(v, "CODEX_CONFIG="); ok {
			if raw != "" {
				t.Fatal("two CODEX_CONFIG entries")
			}
			raw = value
		}
	}
	if !slices.Contains(env, "PATH=/bin") {
		t.Fatalf("env %v", env)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatal(err)
	}
	if config["model_reasoning_summary"] != "none" || config["default_permissions"] != codexProfile {
		t.Fatalf("config %s", raw)
	}
	if _, ok := config["sandbox_mode"]; ok {
		t.Fatalf("sandbox_mode would conflict with default_permissions: %s", raw)
	}
	permissions := config["permissions"].(map[string]any)
	if _, ok := permissions["mine"]; !ok {
		t.Fatalf("the user's profiles were dropped: %s", raw)
	}
	fs := permissions[codexProfile].(map[string]any)["filesystem"].(map[string]any)
	if fs[":root"] != "read" || fs["/home/me"] != "deny" || fs["/repo"] != "deny" || len(fs) != 3 {
		t.Fatalf("filesystem %v", fs)
	}
	if policy := config["shell_environment_policy"].(map[string]any); policy["inherit"] != "core" {
		t.Fatalf("shell environment %v", policy)
	}
}

// TestCodexReviewerRunsInAnExport checks that a Codex reviewer's session
// starts in an export of the change outside the checkout, under a profile
// that denies reads of the home directory and the checkout, and that its
// prompt names neither the checkout nor git.
func TestCodexReviewerRunsInAnExport(t *testing.T) {
	root, c, store := reviewRepo(t)
	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"), []byte("sandbox_mode = \"danger-full-access\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := gitx.Run(root, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	tree, err := gitx.Run(root, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	if c, err = NewCapture(root, c.BaseCommit, tree); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace")
	settings := Settings{Reviewers: []Family{Terra}, Adapters: map[string][]string{"codex": fakeAdapter("codex-capture-prompt", "gpt-6-terra", trace)}}
	v := Run(context.Background(), store, c, Options{Root: root, Intent: "request", Settings: settings})
	if v.Status != StatusClean || v.Reviewers[0].Adapter != codexAdapter {
		t.Fatalf("%+v", v)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"exists repo/change.txt=true", "exists patches.txt=true", "exists files.txt=true", "exists repo/.codex/config.toml=true", "exists .git=false", "exists repo/.git=false"} {
		if !strings.Contains(got, want) {
			t.Errorf("trace lacks %q:\n%s", want, got)
		}
	}
	var workspace, raw string
	for _, line := range strings.Split(got, "\n") {
		if v, ok := strings.CutPrefix(line, "session-cwd="); ok {
			workspace = v
		}
		if v, ok := strings.CutPrefix(line, "CODEX_CONFIG="); ok {
			raw = v
		}
	}
	if workspace == "" || pathInside(root, workspace) || insideGitRepository(workspace) {
		t.Fatalf("session in %q, checkout %q", workspace, root)
	}
	if _, err = os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatalf("workspace left behind: %v", err)
	}
	var config struct {
		DefaultPermissions string `json:"default_permissions"`
		Permissions        map[string]struct {
			Filesystem map[string]string `json:"filesystem"`
		} `json:"permissions"`
	}
	if err = json.Unmarshal([]byte(raw), &config); err != nil {
		t.Fatalf("CODEX_CONFIG %q: %v", raw, err)
	}
	fs := config.Permissions[codexProfile].Filesystem
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if config.DefaultPermissions != codexProfile || fs[":root"] != "read" || fs[home] != "deny" || fs[root] != "deny" {
		t.Fatalf("CODEX_CONFIG %s", raw)
	}
	prompt, err := os.ReadFile(trace + ".prompt")
	if err != nil {
		t.Fatal(err)
	}
	p := string(prompt)
	if strings.Contains(p, root) || strings.Contains(p, "git -C") || !strings.Contains(p, "Repository root: repo\n") || !strings.Contains(p, codexRules) {
		t.Fatalf("prompt:\n%s", p)
	}
}

func TestUsesCodex(t *testing.T) {
	for _, tc := range []struct {
		s    Settings
		want bool
	}{
		{Settings{Reviewers: []Family{Terra}}, true},
		{Settings{Reviewers: []Family{Opus}, Fallbacks: []Family{Sol}}, true},
		{Settings{Reviewers: []Family{Opus, Flash}}, false},
		{Settings{Reviewers: []Family{Terra}, Provider: ProviderCopilot}, !CopilotServes(Terra)},
	} {
		if got := UsesCodex(tc.s); got != tc.want {
			t.Errorf("UsesCodex(%+v) = %v, want %v", tc.s, got, tc.want)
		}
	}
}
