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
	"github.com/BrokkAi/slopcop/internal/review/chatagent"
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
	got, open, err := codexDeniedReads(workspace, link, []string{checkout, "", "relative"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{link, home, checkout}; !slices.Equal(got, want) || open {
		t.Fatalf("denied %v (home open %v), want %v", got, open, want)
	}
	// A checkout that held the workspace would deny it.
	if _, _, err = codexDeniedReads(workspace, home, []string{base}); err == nil || !strings.Contains(err.Error(), "TMPDIR") {
		t.Fatalf("workspace inside the checkout: %v", err)
	}
}

// TestCodexDeniedReadsWithTempInsideHome fakes Windows' layout, where the
// temporary directory is under the home: the home's secret locations are
// denied instead of the home, and the workspace stays readable.
func TestCodexDeniedReadsWithTempInsideHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, checkout := filepath.Join(base, "home"), filepath.Join(base, "checkout")
	local := filepath.Join(home, "AppData", "Local")
	workspace := filepath.Join(local, "Temp", "slopcop-codex-1", "workspace")
	for _, d := range []string{checkout, workspace, filepath.Join(home, ".aws"), filepath.Join(home, ".ssh"), filepath.Join(home, "AppData", "Roaming"), filepath.Join(local, "Google"), filepath.Join(local, "Temp", "other")} {
		if err = os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(home, ".netrc"), filepath.Join(home, "notes.txt")} {
		if err = os.WriteFile(f, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, open, err := codexDeniedReads(workspace, home, []string{checkout})
	if err != nil {
		t.Fatal(err)
	}
	if !open {
		t.Fatal("the rest of the home is readable, so the notice must say so")
	}
	for _, want := range []string{".aws", ".ssh", ".netrc", filepath.Join("AppData", "Roaming"), filepath.Join("AppData", "Local", "Google"), filepath.Join("AppData", "Local", "Temp", "other")} {
		if !slices.Contains(got, filepath.Join(home, want)) {
			t.Errorf("%s is not denied: %v", want, got)
		}
	}
	if !slices.Contains(got, checkout) {
		t.Errorf("the checkout is not denied: %v", got)
	}
	for _, p := range got {
		if insidePath(p, workspace) {
			t.Errorf("%s denies the workspace", p)
		}
		if p == filepath.Join(home, "notes.txt") {
			t.Errorf("only secret locations are denied: %v", got)
		}
	}
}

func TestCodexEnvironment(t *testing.T) {
	env := codexEnvironment([]string{"PATH=/bin", "INITIAL_AGENT_MODE=agent-full-access", `CODEX_CONFIG={"model_reasoning_summary":"none","sandbox_mode":"danger-full-access","permissions":{"mine":{}}}`}, []string{"/home/me", "/repo"}, "", "high")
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
	// The adapter refuses the profile unless a mode is named, and the user's
	// own choice of a wider one must not reach a reviewer.
	if !slices.Contains(env, "INITIAL_AGENT_MODE=read-only") || slices.Contains(env, "INITIAL_AGENT_MODE=agent-full-access") {
		t.Fatalf("the session does not start read-only: %v", env)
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
	if config.DefaultPermissions != codexProfile || fs[":root"] != "read" || fs[root] != "deny" {
		t.Fatalf("CODEX_CONFIG %s", raw)
	}
	// The home is denied whole unless it holds the workspace, as on Windows.
	homeHoldsWorkspace := slices.ContainsFunc(pathForms(home), func(h string) bool { return insidePath(h, workspace) })
	if _, denied := fs[home]; denied == homeHoldsWorkspace {
		t.Fatalf("home %s denied %v, holds the workspace %v: %s", home, denied, homeHoldsWorkspace, raw)
	}
	for p := range fs {
		if p != ":root" && insidePath(p, workspace) {
			t.Fatalf("%s denies the workspace: %s", p, raw)
		}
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

// TestCodexReviewsAChangeToAFileOverTheReadToolLimit checks that a Codex
// reviewer, which pages through files with shell commands, reviews a change
// to a file larger than reviewers with a read tool can hold.
func TestCodexReviewsAChangeToAFileOverTheReadToolLimit(t *testing.T) {
	root, _, store := reviewRepo(t)
	git := func(args ...string) string {
		t.Helper()
		out, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	large := strings.Repeat("value = 1\n", chatagent.MaxChangedFile/5)
	if err := os.WriteFile(filepath.Join(root, "large.py"), []byte(large), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "large file")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "large.py"), []byte(large+"value = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	c, err := NewCapture(root, base, git("write-tree"))
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace")
	settings := Settings{Reviewers: []Family{Terra}, MinCompleted: 1, Adapters: map[string][]string{"codex": fakeAdapter("clean", "gpt-6-terra", trace)}}
	v := Run(context.Background(), store, c, Options{Root: root, Settings: settings})
	if v.Status != StatusClean || len(v.Reviewers) != 1 || v.Reviewers[0].Status != StatusClean || v.Reviewers[0].Adapter != codexAdapter {
		t.Fatalf("want Codex to review the change: %+v", v)
	}
}
