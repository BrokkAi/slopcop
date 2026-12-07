package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/review"
)

// TestReviewNoticesOnlyWhenReviewersStart checks that a check says which
// reviewers run, and what a Codex reviewer can read, once when it starts
// them, and says neither when it reuses the saved review of the same change.
func TestReviewNoticesOnlyWhenReviewersStart(t *testing.T) {
	const reviewing = "slopcop: reviewing with "
	fake := func(model string) config.Adapter {
		return config.Adapter{Command: []string{os.Args[0], "-test.run=^TestFakeAgent$", "--fake-mode=clean", "--fake-model=" + model}}
	}
	for _, tc := range []struct {
		name      string
		review    config.Review
		wantNames string
		wantCodex int
	}{
		{"a Codex reviewer", config.Review{Reviewers: []string{"terra"}}, "terra;", 1},
		// A fallback may start after a reviewer fails, so what it can read
		// is said before any reviewer starts.
		{"a Codex fallback", config.Review{Reviewers: []string{"flash"}, Fallbacks: []string{"terra"}}, "flash;", 1},
		{"no Codex reviewer", config.Review{Reviewers: []string{"flash"}}, "flash;", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, "")
			writeFile(t, repo, "README.md", "changed\n")
			t.Setenv("SLOPCOP_FAKE_ACP", "1")
			tc.review.Adapters = map[string]config.Adapter{"codex": fake("gpt-6-terra"), "dsh": fake("deepseek-flash")}
			if _, err := config.Save(config.Config{Mode: "ai", Review: &tc.review}); err != nil {
				t.Fatal(err)
			}
			codexNotice := "slopcop: " + review.CodexReadNotice()

			code, out, stderr := runCLI(t, "check", "--root", repo, "--format", "json")
			if code != 0 || strings.Contains(out, `"reused": true`) {
				t.Fatalf("first check: exit %d, stdout %s stderr %s", code, out, stderr)
			}
			if got := strings.Count(stderr, reviewing+tc.wantNames); got != 1 {
				t.Errorf("a check that ran its reviewers said %q %d times, want once: %s", reviewing+tc.wantNames, got, stderr)
			}
			if got := strings.Count(stderr, codexNotice); got != tc.wantCodex {
				t.Errorf("a check that ran its reviewers gave the Codex notice %d times, want %d: %s", got, tc.wantCodex, stderr)
			}

			code, out, stderr = runCLI(t, "check", "--root", repo, "--format", "json")
			if code != 0 || !strings.Contains(out, `"reused": true`) {
				t.Fatalf("second check was not a reused review: exit %d, stdout %s stderr %s", code, out, stderr)
			}
			if strings.Contains(stderr, reviewing) || strings.Contains(stderr, "Codex reviewers") {
				t.Errorf("a check that reused its review announced reviewers: %s", stderr)
			}
		})
	}
}
