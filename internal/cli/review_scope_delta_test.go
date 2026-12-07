package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/reposize"
)

// TestReviewScopeDeltaScopesAsTheCheckDoes checks that a review's delta is
// scoped by the check's own review filter: the size filter leaves a large
// data file out, and [review] non_code keeps an excluded document in, as
// documentation.
func TestReviewScopeDeltaScopesAsTheCheckDoes(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("main.go", "package main\n")
	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD^{tree}")
	write("data/big.json", "["+strings.Repeat("1,", 300000)+"1]\n")
	write("docs/guide.md", "# Guide\n")
	write("main.go", "package main\n\nfunc main() {}\n")
	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "change")
	tree := git("rev-parse", "HEAD^{tree}")
	excludeDocs := func(paths []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, p := range paths {
			out[p] = strings.HasPrefix(p, "docs/")
		}
		return out, nil
	}
	scope := reviewScopeDelta(root, excludeDocs, nil, reposize.Review{NonCode: []string{"docs/"}})
	omitted, nonCode, err := scope(base, tree)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(omitted, []string{"data/big.json"}) || !slices.Equal(nonCode, []string{"docs/guide.md"}) {
		t.Fatalf("omitted %v, non-code %v", omitted, nonCode)
	}
}
