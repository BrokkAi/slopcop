package largefiles

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

func TestFindNamesSourceFilesNearTheLimitChangedFirst(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := gitx.Run(root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	text := func(size int) string { return strings.Repeat("x = 1\n", size/6+1) }
	git("init", "-q")
	write("big.rs", text(Limit+10))
	write("near.rs", text(Near+10))
	write("small.rs", text(1000))
	write("image.png", "\x00"+text(Limit))
	write("records/run.jsonl", text(Limit+10))
	write("web/app.min.js", text(Limit+10))
	write("blob.rs", "\x00"+text(Limit))
	write("vendor/lib.js", text(Limit+10))
	write(".slopcop/config.toml", "[check]\nexclude = [\"vendor/**\"]\n")
	// The repository's attributes do not hide a text file.
	write(".gitattributes", "*.rs binary\n")
	git("add", "-A")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	write("near.rs", text(Near+10)+"y = 2\n")
	git("add", "-A")
	tree := git("write-tree")

	got, err := Find(context.Background(), root, base, tree)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Total != 2 || got.Over != 1 || got.Changed != 1 || len(got.Files) != 2 {
		t.Fatalf("report %+v", got)
	}
	if f := got.Files[0]; f.Path != "near.rs" || !f.Changed || f.Over {
		t.Fatalf("first file %+v, want the changed near.rs", f)
	}
	if f := got.Files[1]; f.Path != "big.rs" || f.Changed || !f.Over {
		t.Fatalf("second file %+v, want big.rs over the limit", f)
	}
}

func TestFindIsNilWithoutLargeFiles(t *testing.T) {
	root := t.TempDir()
	if _, err := gitx.Run(root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := gitx.Run(root, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	tree, err := gitx.Run(root, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Find(context.Background(), root, "", strings.TrimSpace(tree))
	if err != nil || got != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}
