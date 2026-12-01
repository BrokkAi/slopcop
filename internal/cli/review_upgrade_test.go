package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
)

// TestAnUpgradeReusesTheSavedReview checks that a check by a newer slopcop
// reuses the review of unchanged content: one with findings, one with an
// override made since, even after a new intent, and one that approved the
// tree.
func TestAnUpgradeReusesTheSavedReview(t *testing.T) {
	for _, tc := range []struct {
		name, agent, intent, want string
		override                  bool
	}{
		{name: "findings", agent: "findings", intent: "add the feature", want: "findings"},
		{name: "overridden finding, new intent", agent: "findings", intent: "defer that one", want: "clean", override: true},
		{name: "approved tree", agent: "clean", intent: "add the feature", want: "clean"},
		{name: "approved tree, new intent", agent: "clean", intent: "squash the commits", want: "clean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, "")
			writeFile(t, repo, "README.md", "changed\n")
			t.Setenv("SLOPCOP_FAKE_ACP", "1")
			cfg := config.Config{Mode: "ai", Review: &config.Review{Reviewers: []string{"terra"}, Adapters: map[string]config.Adapter{"codex": {Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=" + tc.agent}}}}}
			if _, err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			type reviewDoc struct {
				Status   string `json:"status"`
				Reused   bool   `json:"reused"`
				Findings []struct {
					ID string `json:"id"`
				} `json:"findings"`
			}
			check := func(version, intent string) reviewDoc {
				var stdout, stderr bytes.Buffer
				execute(context.Background(), []string{"check", "--root", repo, "--format", "json", "--intent", intent}, version, &stdout, &stderr)
				var doc struct {
					Review reviewDoc `json:"review"`
				}
				if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
					t.Fatalf("%v: %s%s", err, stdout.String(), stderr.String())
				}
				return doc.Review
			}
			first := check("v0.0.30", "add the feature")
			if first.Reused || first.Status != tc.agent {
				t.Fatalf("first check: %+v", first)
			}
			if tc.override {
				if code, out, stderr := runCLI(t, "override", "--root", repo, first.Findings[0].ID, "--reason", "it does not hold"); code != 0 {
					t.Fatalf("override: exit %d %s%s", code, out, stderr)
				}
			}
			if second := check("v0.0.31", tc.intent); !second.Reused || second.Status != tc.want {
				t.Fatalf("after the upgrade: %+v", second)
			}
		})
	}
}
