package reposize

import (
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func write(t *testing.T, root, name string, size int) {
	t.Helper()
	writeText(t, root, name, strings.Repeat("x", size))
}

func writeText(t *testing.T, root, name, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repository commits files, each name mapped to its size, and returns the
// repository and the commit.
func repository(t *testing.T, files map[string]int) (string, string) {
	t.Helper()
	// A user's global excludes file must not change what counts.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	writeText(t, home, "config/git/ignore", "records/\n")
	root := t.TempDir()
	git(t, root, "init", "-q", "-b", "main", ".")
	git(t, root, "config", "user.email", "test@example.com")
	git(t, root, "config", "user.name", "Test")
	for name, size := range files {
		write(t, root, name, size)
	}
	git(t, root, "add", "-A", "-f")
	git(t, root, "commit", "-qm", "base")
	return root, git(t, root, "rev-parse", "HEAD")
}

// bySize is a checkout near the bytes bound.
var bySize = &Usage{Bytes: 1, MaxBytes: 1}

func paths(entries []Entry) []string {
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Path)
	}
	return names
}

func TestComputeNamesTheChildThatHoldsMostOfADirectory(t *testing.T) {
	root, base := repository(t, map[string]int{
		".agents/records/a.json": 9000,
		".agents/records/b.json": 9000,
		".agents/plans/p.md":     100,
		"src/main.go":            3000,
		"src/util/u.go":          2000,
		"dump.sql":               4000,
		"README.md":              10,
	})
	breakdown, err := Compute(context.Background(), root, base, bySize)
	if err != nil {
		t.Fatal(err)
	}
	if breakdown.Base != base || breakdown.Files != 7 || breakdown.Bytes != 27110 || breakdown.ExcludedFiles != 0 || breakdown.RankedBy != RankedByBytes {
		t.Fatalf("totals = %+v", breakdown)
	}
	want := []Entry{
		{Path: ".agents/records", Directory: true, Files: 2, Bytes: 18000, Pattern: ".agents/records/**"},
		{Path: "src", Directory: true, Files: 2, Bytes: 5000, Pattern: "src/**"},
		{Path: "dump.sql", Files: 1, Bytes: 4000, Pattern: "/dump.sql"},
		{Path: "README.md", Files: 1, Bytes: 10, Pattern: "/README.md"},
	}
	if !reflect.DeepEqual(breakdown.Largest, want) {
		t.Fatalf("largest = %+v", breakdown.Largest)
	}
}

func TestComputeLeavesOutWhatTheRepositoryAlreadyExcludes(t *testing.T) {
	root, base := repository(t, map[string]int{
		"vendor/lib.js":         5000,
		"web/dist/app.js":       4000,
		"web/src/app.ts":        100,
		"fixtures/big.json":     3000,
		"fixtures/keep.json":    50,
		"src/main.go":           200,
		"untracked/data.bin":    2500,
		"symlinked/ignored.txt": 1500,
	})
	writeText(t, root, ".bifrostignore", "vendor/\n")
	writeText(t, root, "web/.bifrostignore", "dist/\n")
	// Untracked, but part of the change a check of the working tree sends.
	writeText(t, root, "untracked/.bifrostignore", "*.bin\n")
	writeText(t, root, ".slopcop/config.toml", "service_url = \"https://example.com\"\n\n[check]\nexclude = [\"fixtures/*.json\", \"!fixtures/keep.json\"]\n")
	if err := os.Symlink("../.bifrostignore", filepath.Join(root, "symlinked", ".bifrostignore")); err != nil {
		t.Fatal(err)
	}
	breakdown, err := Compute(context.Background(), root, base, bySize)
	if err != nil {
		t.Fatal(err)
	}
	// The ignore files written after the base commit are not in its tree, so
	// only the base's files count.
	if breakdown.ExcludedFiles != 4 || breakdown.ExcludedBytes != 5000+4000+3000+2500 {
		t.Fatalf("excluded = %d files, %d bytes", breakdown.ExcludedFiles, breakdown.ExcludedBytes)
	}
	if got := paths(breakdown.Largest); !reflect.DeepEqual(got, []string{"symlinked/ignored.txt", "src/main.go", "web/src", "fixtures/keep.json"}) {
		t.Fatalf("largest = %v", got)
	}
	if !breakdown.HasCheck || !reflect.DeepEqual(breakdown.Exclude, []string{"fixtures/*.json", "!fixtures/keep.json"}) || breakdown.ConfigError != "" {
		t.Fatalf("config = %+v", breakdown)
	}
}

func TestComputeSaysWhenTheConfigDoesNotParse(t *testing.T) {
	root, base := repository(t, map[string]int{"a/b.txt": 10})
	writeText(t, root, ".slopcop/config.toml", "[check\nexclude = [\n")
	breakdown, err := Compute(context.Background(), root, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(breakdown.ConfigError, ".slopcop/config.toml does not parse") || breakdown.HasCheck || breakdown.Files != 1 {
		t.Fatalf("breakdown = %+v", breakdown)
	}
}

func TestComputeRanksByTheBoundTheRepositoryIsCloserTo(t *testing.T) {
	files := map[string]int{"big/blob.bin": 10000}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		files["many/"+name+".txt"] = 1
	}
	root, base := repository(t, files)
	breakdown, err := Compute(context.Background(), root, base, &Usage{Files: 45000, MaxFiles: 50000, Bytes: 10 << 20, MaxBytes: 512 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if breakdown.RankedBy != RankedByFiles || breakdown.Largest[0].Path != "many" || breakdown.Largest[0].Files != 6 {
		t.Fatalf("by files = %+v", breakdown)
	}
	breakdown, err = Compute(context.Background(), root, base, &Usage{Files: 100, MaxFiles: 50000, Bytes: 500 << 20, MaxBytes: 512 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if breakdown.RankedBy != RankedByBytes || breakdown.Largest[0].Path != "big/blob.bin" {
		t.Fatalf("by bytes = %+v", breakdown)
	}
}

func TestComputeListsAtMostFive(t *testing.T) {
	files := map[string]int{}
	for i, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		files[name+"/x"] = 10 * (i + 1)
		files[name+"/y"] = 10 * (i + 1)
	}
	root, base := repository(t, files)
	breakdown, err := Compute(context.Background(), root, base, bySize)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(breakdown.Largest); !reflect.DeepEqual(got, []string{"g", "f", "e", "d", "c"}) {
		t.Fatalf("largest = %v", got)
	}
}

// TestComputeWithoutUsageRanksByTheLocalTree covers a repository_too_large
// refusal, which carries no counts: the local tree decides.
func TestComputeWithoutUsageRanksByTheLocalTree(t *testing.T) {
	root, base := repository(t, map[string]int{"a/b": 1, "a/c": 1, "big": 100})
	breakdown, err := Compute(context.Background(), root, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if breakdown.RankedBy != RankedByFiles || breakdown.Largest[0].Path != "a" {
		t.Fatalf("breakdown = %+v", breakdown)
	}
}

func TestComputeFailsOnAnUnknownBase(t *testing.T) {
	root, _ := repository(t, map[string]int{"a": 1})
	if _, err := Compute(context.Background(), root, strings.Repeat("0", 40), nil); err == nil {
		t.Fatal("want an error")
	}
}

func TestPatternEscapesGitignoreSyntax(t *testing.T) {
	for _, tc := range []struct {
		name      string
		directory bool
		want      string
	}{
		{".agents/records", true, ".agents/records/**"},
		{"dump.sql", false, "/dump.sql"},
		{"#notes", true, `\#notes/**`},
		{"!bang", false, `/\!bang`},
		{"a[1]*?", false, `/a\[1]\*\?`},
		{"trailing ", false, `/trailing\ `},
	} {
		if got := Pattern(tc.name, tc.directory); got != tc.want {
			t.Errorf("Pattern(%q) = %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestExcludedPathsReadsTheExclusionsFromTheTree(t *testing.T) {
	root, _ := repository(t, map[string]int{"data/a.json": 10, "src/main.go": 10})
	writeText(t, root, ".slopcop/config.toml", "[check]\nexclude = [\"data/\", \".slopcop/\", \"*.json\", \"*.rqlp\"]\n")
	writeText(t, root, "data/.bifrostignore", "*\n")
	writeText(t, root, ".bifrostignore", "*.tmp\n")
	git(t, root, "add", "-A")
	tree := git(t, root, "write-tree")
	// What the disk says but the tree does not, such as an ignored or
	// skip-worktree edit, is not what the service checks.
	writeText(t, root, ".slopcop/config.toml", "[check]\nexclude = [\"src/\"]\n")
	writeText(t, root, "src/.bifrostignore", "*\n")
	got, err := ExcludedPaths(context.Background(), root, tree, []string{
		"data/a.json", "Data/b.txt", "data/.bifrostignore", ".slopcop/config.toml", ".slopcop/policies/x.rqlp",
		".bifrost/suppressions.json", "src/main.go", "src/scratch.tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The runner matches case-sensitively, so Data/ is not data/ even where
	// the disk does not tell them apart.
	if want := map[string]bool{"data/a.json": true, "src/scratch.tmp": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("excluded = %v; want %v", got, want)
	}
}

func TestGitGlobMatchesAsGitDoes(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"[!a]*.lock", "Cargo.lock", true},
		{"[^C]*.lock", "Cargo.lock", false},
		{"[[:upper:]]*.lock", "Cargo.lock", true},
		{"[[:upper:]]*.lock", "yarn.lock", false},
		{"[![:digit:]]om.xml", "pom.xml", true},
		{"[]x]", "]", true},
		{"[[:punct:]]x", "]x", true},
		{"\\*.lock", "*.lock", true},
		{"[C-]*.lock", "Cargo.lock", true},
		{"[-C]*.lock", "-x.lock", true},
		{"[!-]*.lock", "Cargo.lock", true},
		{"[a-c]*.lock", "Cargo.lock", false},
	} {
		matched, err := path.Match(gitGlob(tc.pattern), tc.name)
		if err != nil || matched != tc.want {
			t.Errorf("%q (as %q) on %q = %v, %v; want %v", tc.pattern, gitGlob(tc.pattern), tc.name, matched, err, tc.want)
		}
	}
}

// A lockfile a file-name pattern excludes still reaches the dependency
// check; one under an excluded directory, by [check] exclude or a
// .bifrostignore, or excluded by a path, does not.
func TestExcludedPastNameSetsAsideOnlyFileNamePatterns(t *testing.T) {
	root, _ := repository(t, map[string]int{"src/main.go": 10})
	writeText(t, root, ".slopcop/config.toml", "[check]\nexclude = [\"fixtures/**\", \"Cargo.lock\", \"*.lock\", \"!kept.lock/\", \"[!a]*.mod\", \"pom.xml\", \"tools/go.mod\", \"build\"]\n")
	writeText(t, root, "vendor/.bifrostignore", "*\n")
	// A nested pattern applies only below its directory, so it does not
	// name the directory it is in.
	writeText(t, root, "samples.json/.bifrostignore", "*.json\n")
	git(t, root, "add", "-A")
	tree := git(t, root, "write-tree")
	paths := []string{
		"Cargo.lock", "web/yarn.lock", "app/pom.xml", "go.mod",
		"fixtures/pom.xml", "fixtures/policy/rule/near-miss/pom.xml", "fixtures/Cargo.lock",
		"vendor/lib/Cargo.lock", "tools/go.mod", "build/package-lock.json",
		"sample.lock/Cargo.lock", "samples.json/package-lock.json",
		// A directory negation brings kept.lock/ back, so the lockfile under
		// it is excluded by its name alone.
		"kept.lock/Cargo.lock",
	}
	got, err := ExcludedPastName(context.Background(), root, tree, paths)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"fixtures/pom.xml": true, "fixtures/policy/rule/near-miss/pom.xml": true, "fixtures/Cargo.lock": true,
		"vendor/lib/Cargo.lock": true, "tools/go.mod": true, "build/package-lock.json": true,
		// *.lock also names the directory sample.lock, so it excludes the
		// lockfile by its directory.
		"sample.lock/Cargo.lock": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("excluded past name = %v; want %v", got, want)
	}
	// Every path is excluded all the same.
	all, err := ExcludedPaths(context.Background(), root, tree, paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(paths) {
		t.Fatalf("excluded = %v; want all of %q", all, paths)
	}
}

func TestExcludedPathsExcludesNothingWhenIgnoreDirectoriesDifferOnlyInCase(t *testing.T) {
	got, err := excludedPaths(context.Background(), []string{"data/a", "Data/b", "src/c", "src/keep"}, nil, map[string][]byte{
		"data": []byte("*\n"),
		"Data": []byte("*\n"),
		"src":  []byte("*\n!keep\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// One file cannot stand for both directories, and leaving one out could
	// drop a negation, so the ignore files exclude nothing.
	if len(got) != 0 {
		t.Fatalf("excluded = %v; want nothing", got)
	}
}

func TestStrictExcludeReadsOnlyWhatTheServiceReads(t *testing.T) {
	for config, want := range map[string][]string{
		"[check]\nexclude = [\"a/**\"]\n":                                           {"a/**"},
		"[check]\nexclude = [\"a/**\"]\n[[check.exclude_rules]]\npaths = [\"b\"]\n": {"a/**"},
		"[Check]\nexclude = [\"a/**\"]\n":                                           nil,
		"[check]\nExclude = [\"a/**\"]\n":                                           nil,
		"[check]\nexclude = [\"a/**\"]\nunknown = 1\n":                              nil,
		"[check]\nexclude = \"a/**\"\n":                                             nil,
		"[check]\nexclude = [1]\n":                                                  nil,
		"[check\n":                                                                  nil,
		"[check]\nexclude = [\"a/**\"]\nfail_on = \"warning\"\n":                    {"a/**"},
		"[check]\nexclude = [\"a/**\"]\nfail_on = \"info\"\n":                       nil,
		"[check]\nexclude = [\"a/**\"]\nfail_on = 2\n":                              nil,
	} {
		if got := strictExclude([]byte(config)); !reflect.DeepEqual(got, want) {
			t.Errorf("strictExclude(%q) = %q; want %q", config, got, want)
		}
	}
}

func TestStrictFailOnReadsOnlyWhatTheServiceReads(t *testing.T) {
	for config, want := range map[string]string{
		"[check]\nfail_on = \"warning\"\n":                  "warning",
		"[check]\nfail_on = \"never\"\nexclude = [\"a\"]\n": "never",
		"[check]\nFail_On = \"warning\"\n":                  "",
		"[check]\nfail_on = \"Warning\"\n":                  "",
		"[check]\nfail_on = \"info\"\n":                     "",
		"[check]\nfail_on = 1\n":                            "",
		"[gate]\nfail_on = \"warning\"\n":                   "",
		"[check\n":                                          "",
		"":                                                  "",
		"[check]\nfail_on = \"never\"\nexclude = \"a\"\n":   "",
		"[check]\nfail_on = \"never\"\nunknown = 1\n":       "",
	} {
		if got := strictFailOn([]byte(config)); got != want {
			t.Errorf("strictFailOn(%q) = %q; want %q", config, got, want)
		}
	}
}

// RepositoryFailOn reads the tree it is given, not the disk, and only a
// regular file at the root, as the runner does.
func TestRepositoryFailOnReadsTheTree(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", ".")
	if err := os.MkdirAll(filepath.Join(dir, ".slopcop"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	empty := git(t, dir, "write-tree")
	if got, err := RepositoryFailOn(context.Background(), dir, empty); err != nil || got != "" {
		t.Fatalf("no config: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".slopcop", "config.toml"), []byte("[check]\nfail_on = \"note\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	tree := git(t, dir, "write-tree")
	if got, err := RepositoryFailOn(context.Background(), dir, tree); err != nil || got != "note" {
		t.Fatalf("config: %q, %v", got, err)
	}
	// The disk moved on; the tree did not.
	if err := os.WriteFile(filepath.Join(dir, ".slopcop", "config.toml"), []byte("[check]\nfail_on = \"error\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := RepositoryFailOn(context.Background(), dir, tree); err != nil || got != "note" {
		t.Fatalf("after a disk edit: %q, %v", got, err)
	}
}
