package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestGateAllowsPushOfPublishedCommits covers a release pushing a commit
// already on main to a deploy branch from a checkout whose HEAD is unchecked.
func TestGateAllowsPushOfPublishedCommits(t *testing.T) {
	remote := t.TempDir()
	gitAt(t, remote, "init", "--bare", "-b", "main")
	repo := testInitRepo(t)
	gitAt(t, repo, "config", "user.name", "Test")
	gitAt(t, repo, "config", "user.email", "test@example.com")
	gitAt(t, repo, "remote", "add", "origin", remote)
	// Name the branch, whatever init.defaultBranch says, for main~1 below.
	gitAt(t, repo, "checkout", "-q", "-b", "main")
	commit := func(name string) string {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		gitAt(t, repo, "add", name)
		gitAt(t, repo, "commit", "-m", name)
		return gitAt(t, repo, "rev-parse", "HEAD")
	}
	first := commit("a")
	published := commit("b")
	gitAt(t, repo, "push", "origin", "HEAD:refs/heads/main")
	unpublished := commit("c")
	// The gate is armed and HEAD's tree has no check.
	if err := os.MkdirAll(filepath.Join(repo, ".git", "slopcop"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A remote-tracking ref a command line wrote says nothing about the
	// remote.
	gitAt(t, repo, "update-ref", "refs/remotes/origin/forged", unpublished)
	// A remote whose push goes to origin's repository and to an empty one:
	// the empty one lacks the commit.
	empty := t.TempDir()
	gitAt(t, empty, "init", "--bare")
	gitAt(t, repo, "remote", "add", "mirror", remote)
	gitAt(t, repo, "config", "--add", "remote.mirror.pushurl", remote)
	gitAt(t, repo, "config", "--add", "remote.mirror.pushurl", empty)
	// A replace ref that grafts a new commit onto the published one does
	// not make the new commit published.
	grafted := gitAt(t, repo, "commit-tree", "-m", "grafted", unpublished+"^{tree}")
	gitAt(t, repo, "replace", "--graft", grafted, published)
	// A replace ref that swaps a tag for one at the published commit does
	// not change what pushing the tag sends.
	gitAt(t, repo, "tag", "-a", "-m", "bad", "bad", unpublished)
	gitAt(t, repo, "tag", "-a", "-m", "good", "good", published)
	gitAt(t, repo, "replace", gitAt(t, repo, "rev-parse", "refs/tags/bad"), gitAt(t, repo, "rev-parse", "refs/tags/good"))
	// Chained rewrites: the push goes to the empty repository, which a
	// second insteadOf would turn back into origin's.
	middle := t.TempDir()
	gitAt(t, middle, "init", "--bare")
	gitAt(t, repo, "remote", "add", "chain", "alias:repo")
	gitAt(t, repo, "config", "url."+middle+".insteadOf", "alias:repo")
	gitAt(t, repo, "config", "url."+remote+".insteadOf", middle)

	for _, tc := range []struct {
		command string
		blocked bool
	}{
		{"git push origin " + published + ":refs/heads/staging", false},
		{"git push origin " + first + ":staging", false},
		{"git push --dry-run origin " + published + ":staging " + first + ":other", false},
		{"git -C " + repo + " push origin main~1:staging", false},
		{"git -C " + repo + " push origin HEAD~1:staging", false},
		{"git push origin " + unpublished + ":staging", true},
		{"git push origin HEAD:staging", true},
		{"git push origin " + published + ":staging " + unpublished + ":other", true},
		{"git push origin", true},
		{"git push", true},
		{"git push --force origin " + published + ":staging", true},
		{"git push origin +" + published + ":staging", true},
		{"git push --all origin", true},
		// --follow-tags adds only tags of commits the refspec sends.
		{"git push --follow-tags origin " + published + ":staging", false},
		{"git push origin " + published, true},
		{"git push origin refs/heads/*:refs/heads/*", true},
		{"git push origin " + published + ":staging && git push origin HEAD", true},
		{"git push origin " + published + ":staging; true", true},
		{"git push origin $SHA:staging", true},
		{"GIT_DIR=x git push origin " + published + ":staging", true},
		{"git -c k=v push origin " + published + ":staging", true},
		{"git push nosuchremote " + published + ":staging", true},
		// Every push URL must hold the commit.
		{"git push mirror " + published + ":staging", true},
		{"git push chain " + published + ":staging", true},
		{"git push origin " + grafted + ":staging", true},
		{"git push origin refs/tags/bad:refs/tags/new", true},
		// A literal URL may be rewritten by pushInsteadOf; only a
		// configured remote is read.
		{"git push " + remote + " " + published + ":staging", true},
	} {
		payload, _ := json.Marshal(map[string]any{"cwd": repo, "tool_name": "Bash", "tool_input": map[string]string{"command": tc.command}})
		cmd := newGateCommand()
		cmd.SetIn(bytes.NewReader(payload))
		cmd.SetArgs([]string{"--hook", "claude"})
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)
		err := cmd.Execute()
		if (err != nil) != tc.blocked {
			t.Errorf("%q: blocked %v, want %v: %s", tc.command, err != nil, tc.blocked, errOut.String())
		}
	}
}
