package cli

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// The source files auditEmbeddedExcluded reads for embeds.
var auditEmbedSources = []string{
	"*.go", "*.rs",
	"*.js", "*.jsx", "*.mjs", "*.cjs", "*.ts", "*.tsx", "*.mts", "*.cts",
	"*.vue", "*.svelte", "*.astro",
}

var (
	// auditIncludeMacro is Rust's include_str!("x") or include_bytes!("x").
	auditIncludeMacro = regexp.MustCompile(`include_(str|bytes)!\s*\(\s*"([^"]+)"`)
	// auditRawImport is a bundler's `import x from "./x.md?raw"`.
	auditRawImport = regexp.MustCompile(`["'](\.{1,2}/[^"'?]+)\?raw["']`)
)

// auditEmbeddedExcluded lists the excluded files that kept code embeds: a
// `//go:embed` pattern, a Rust include_str! or include_bytes!, or a
// bundler's `?raw` import. Such a file ships inside the product, so it is
// product code however it is named. Finding them takes one git grep over the
// tree; a failure finds nothing, since this is advice, not a gate.
func auditEmbeddedExcluded(root, tree string, excluded []string, kept []auditFile) []auditEmbedded {
	if len(excluded) == 0 || len(kept) == 0 {
		return nil
	}
	keptSet := make(map[string]bool, len(kept))
	for _, file := range kept {
		keptSet[file.path] = true
	}
	args := []string{"-c", "core.quotePath=false", "grep", "-z", "-n", "-I", "-E",
		"-e", `//go:embed[[:space:]]`, "-e", `include_(str|bytes)!`, "-e", `\?raw["']`, tree, "--"}
	out, err := gitx.RunBytes(root, nil, append(args, auditEmbedSources...)...)
	if err != nil {
		// git grep exits 1 when nothing matches.
		return nil
	}
	found := map[string]string{}
	for _, record := range bytes.Split(out, []byte{'\n'}) {
		fields := strings.SplitN(string(record), "\x00", 3)
		if len(fields) != 3 {
			continue
		}
		source := strings.TrimPrefix(fields[0], tree+":")
		if !keptSet[source] || auditTestPath(source) {
			// A test that embeds its fixtures ships none of them.
			continue
		}
		line, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		where := source + ":" + strconv.Itoa(line)
		for _, ref := range auditEmbedRefs(source, fields[2]) {
			for _, name := range excluded {
				if _, seen := found[name]; !seen && !auditTestPath(name) && ref.matches(name) {
					found[name] = ref.kind + " in " + where
				}
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	result := make([]auditEmbedded, 0, len(found))
	for name, by := range found {
		result = append(result, auditEmbedded{Path: name, By: by})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	if len(result) > auditSkippedListed {
		result = result[:auditSkippedListed]
	}
	return result
}

// auditTestDirs are directories that hold tests or the data tests load.
var auditTestDirs = map[string]bool{
	"test": true, "tests": true, "__tests__": true, "testdata": true, "test-data": true,
	"fixtures": true, "__fixtures__": true, "__snapshots__": true, "testutil": true,
}

// auditTestSuffixes end the names of test files.
var auditTestSuffixes = []string{
	"_test.go", "_tests.rs", "/tests.rs",
	".test.js", ".test.jsx", ".test.mjs", ".test.ts", ".test.tsx", ".test.mts",
	".spec.js", ".spec.jsx", ".spec.mjs", ".spec.ts", ".spec.tsx", ".spec.mts",
}

// auditTestPath reports whether a path is a test or the data one loads, by
// its name. Code inside a test module of a source file is not told apart.
func auditTestPath(name string) bool {
	for _, suffix := range auditTestSuffixes {
		if strings.HasSuffix("/"+name, suffix) {
			return true
		}
	}
	parts := strings.Split(name, "/")
	for _, dir := range parts[:len(parts)-1] {
		if auditTestDirs[strings.ToLower(dir)] {
			return true
		}
	}
	return false
}

// auditEmbedRef is one embedded path, resolved from the repository root.
type auditEmbedRef struct {
	kind string
	// pattern is a path, or a glob for go:embed, which also takes every
	// file under a directory it matches.
	pattern string
	glob    bool
}

func (r auditEmbedRef) matches(name string) bool {
	if !r.glob {
		return name == r.pattern
	}
	for candidate := name; candidate != "." && candidate != "/"; candidate = path.Dir(candidate) {
		if ok, _ := path.Match(r.pattern, candidate); ok {
			return true
		}
	}
	return false
}

// auditEmbedRefs reads the embeds on one line of source.
func auditEmbedRefs(source, text string) []auditEmbedRef {
	dir := path.Dir(source)
	var refs []auditEmbedRef
	if _, patterns, ok := strings.Cut(text, "//go:embed"); ok && strings.HasSuffix(source, ".go") {
		for _, pattern := range auditGoEmbedPatterns(patterns) {
			pattern = strings.TrimPrefix(pattern, "all:")
			refs = append(refs, auditEmbedRef{kind: "go:embed", pattern: path.Join(dir, pattern), glob: true})
		}
	}
	if strings.HasSuffix(source, ".rs") {
		for _, match := range auditIncludeMacro.FindAllStringSubmatch(text, -1) {
			refs = append(refs, auditEmbedRef{kind: "include_" + match[1] + "!", pattern: path.Join(dir, match[2])})
		}
	}
	for _, match := range auditRawImport.FindAllStringSubmatch(text, -1) {
		refs = append(refs, auditEmbedRef{kind: "?raw import", pattern: path.Join(dir, match[1])})
	}
	return refs
}

// auditGoEmbedPatterns splits a //go:embed line's patterns, which may be
// quoted with "" or “.
func auditGoEmbedPatterns(text string) []string {
	var patterns []string
	text = strings.TrimSpace(text)
	for text != "" {
		var pattern string
		switch text[0] {
		case '"', '`':
			quote := text[0]
			end := strings.IndexByte(text[1:], quote)
			if end < 0 {
				return patterns
			}
			pattern, text = text[1:end+1], text[end+2:]
			if unquoted, err := strconv.Unquote(`"` + pattern + `"`); quote == '"' && err == nil {
				pattern = unquoted
			}
		default:
			end := strings.IndexAny(text, " \t")
			if end < 0 {
				end = len(text)
			}
			pattern, text = text[:end], text[end:]
		}
		if pattern != "" {
			patterns = append(patterns, pattern)
		}
		text = strings.TrimSpace(text)
	}
	return patterns
}
