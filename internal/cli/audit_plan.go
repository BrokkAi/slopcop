package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/reposize"
	"github.com/BrokkAi/slopcop/internal/service"
)

// The service holds one check to this much, shared by the patch and the
// audited files (MAX_CHANGE_BYTES and MAX_CHANGED_FILES in its contract).
const (
	auditServiceMaxBytes int64 = 4 << 20
	auditServiceMaxFiles       = 2000
)

// The default slice is well under that ceiling: every rule still has to
// finish inside its own deadline, and a check that runs out of time answers
// incomplete. One megabyte of Python left eight rules timed out on the
// hosted service, where a quarter of that left one.
const (
	auditDefaultMaxBytes int64 = 512 << 10
	auditDefaultMaxFiles       = 300
)

// auditModulesPath is the module map a repository can check in.
const auditModulesPath = ".slopcop/audit-modules.json"

// auditListed bounds each breakdown and the skipped files a plan names.
const (
	auditListed        = 15
	auditSkippedListed = 50
)

// Reasons a tracked file is left out of an audit.
const (
	auditSkipBinary    = "binary"
	auditSkipLarge     = "large"
	auditSkipGenerated = "generated"
	auditSkipConfig    = "config"
)

// auditFile is one tracked file an audit may send.
type auditFile struct {
	path  string
	bytes int64
	lines int
	// blob is the file's git object id, so a slice can tell its contents
	// changed.
	blob string
}

// auditModule is one entry of a module map: a named part of the codebase,
// what could go wrong there, and the paths that belong to it. A path is a
// directory prefix or a glob in which `*` also crosses `/`.
type auditModule struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Paths       []string `json:"paths,omitempty"`
}

// auditModuleRef names a module a slice covers.
type auditModuleRef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// auditCount is what one directory or file extension holds.
type auditCount struct {
	Path  string `json:"path"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
	// Pattern is the [check] exclude line that would leave a directory out.
	Pattern string `json:"pattern,omitempty"`
}

// auditSkipped is a tracked file the audit leaves out, and why.
type auditSkipped struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Reason string `json:"reason"`
}

// auditSlice is one check-sized part of the audit.
type auditSlice struct {
	Name    string           `json:"name"`
	Modules []auditModuleRef `json:"modules,omitempty"`
	Files   int              `json:"files"`
	Bytes   int64            `json:"bytes"`
	Lines   int              `json:"lines"`
	// Directories are the slice's largest directories, to say what it covers
	// without listing every file.
	Directories []auditCount `json:"directories"`
	// Paths lists every file, under --verbose.
	Paths []string `json:"paths,omitempty"`
	// Sent says when an earlier audit run sent this same slice, if one did.
	Sent  *auditSent `json:"sent,omitempty"`
	paths []string
	// contents is a digest of the slice's paths and their blobs: the same
	// slice, in the ledger, is the same files with the same contents.
	contents string
}

// auditPlan is what an audit would send: the files in scope, split into
// slices that each fit one check.
type auditPlan struct {
	Base string `json:"base"`
	Tree string `json:"tree"`
	// Files, Bytes and Lines count what the slices hold.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	Lines int   `json:"lines"`
	// Checks is how many hosted checks the whole audit sends: one per slice.
	Checks   int   `json:"checks"`
	MaxBytes int64 `json:"maxBytes"`
	MaxFiles int   `json:"maxFiles"`
	// ChangeFiles and ChangeBytes are the working-tree change every slice
	// carries, which comes out of each slice's budget.
	ChangeFiles int `json:"changeFiles,omitempty"`
	ChangeBytes int `json:"changeBytes,omitempty"`
	// ExcludedFiles and ExcludedBytes count what .bifrostignore, [check]
	// exclude and --exclude leave out. Exclude is the [check] exclude list
	// the working tree's .slopcop/config.toml has.
	ExcludedFiles int      `json:"excludedFiles"`
	ExcludedBytes int64    `json:"excludedBytes"`
	Exclude       []string `json:"exclude,omitempty"`
	HasCheck      bool     `json:"hasCheck,omitempty"`
	// ConfigError is always present, empty when the config was read.
	ConfigError string `json:"configError"`
	// EmbeddedExcluded lists excluded files that audited code embeds, such
	// as a prompt a `//go:embed` compiles into the binary: they ship, so an
	// exclusion that leaves them out hides product code from every check.
	EmbeddedExcluded []auditEmbedded `json:"embeddedExcluded,omitempty"`
	// SkippedFiles counts the files left out for another reason; Skipped
	// names the largest.
	SkippedFiles int            `json:"skippedFiles"`
	Skipped      []auditSkipped `json:"skipped,omitempty"`
	// ByExtension and ByDirectory say where the audited bytes are, so a
	// reader can see what is worth excluding before paying to check it.
	ByExtension []auditCount `json:"byExtension"`
	ByDirectory []auditCount `json:"byDirectory"`
	// ModuleMap is the module map read, UnmappedFiles how many files no
	// module matched, and Unmapped every one of them by path.
	ModuleMap     string   `json:"moduleMap,omitempty"`
	UnmappedFiles *int     `json:"unmappedFiles,omitempty"`
	Unmapped      []string `json:"unmapped,omitempty"`
	// Workspace is the workspace the audit's checks would be billed to.
	Workspace *auditWorkspace `json:"workspace,omitempty"`
	// ChangesEstimate is, where the workspace's plan is priced by change,
	// about the most the whole audit adds to its one change, in changes, if
	// no earlier check counted toward that change: auditChangeEstimate.
	// Earlier checks of the branch can add one more block of 8.
	// Absent without workspace.changes.
	ChangesEstimate *float64     `json:"changesEstimate,omitempty"`
	Slices          []auditSlice `json:"slices"`
}

// auditWorkspace names the workspace an audit bills, and how it was chosen.
// Name is empty when it could not be learned without asking the service.
type auditWorkspace struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Source string `json:"source"`
	// Credits is what funds the workspace's checks, free checks first, so a
	// plan can say what its slices would cost before any is sent. Nil when
	// the service did not say: no login, another workspace than the login's
	// own, or a workspace never charged for a check.
	Credits *service.Credits `json:"credits,omitempty"`
	// Changes is the workspace's plan when the service prices by reviewed
	// change, in place of Credits, so a plan can say what is left before
	// any check is sent. Nil as Credits is, and from a service that prices
	// by check.
	Changes *service.Changes `json:"changes,omitempty"`
}

// auditEmbedded is an excluded file that code the audit keeps embeds.
type auditEmbedded struct {
	Path string `json:"path"`
	// By is where it is embedded: the kind of reference, then file:line.
	By string `json:"by"`
}

// auditBudget is the room one slice has.
type auditBudget struct {
	bytes int64
	files int
}

func (b auditBudget) fits(files []auditFile) bool {
	var total int64
	for _, file := range files {
		total += file.bytes
	}
	return len(files) <= b.files && total <= b.bytes
}

// auditPlanInput is what planAudit reads.
type auditPlanInput struct {
	root, base, tree string
	// pathspecs narrow the audit to these repository-relative files or
	// directories; none means the whole tree.
	pathspecs []string
	// exclude holds extra gitignore-style patterns, for this audit only.
	exclude []string
	// modules is a module map file, or "" to read the repository's.
	modules string
	budget  auditBudget
	verbose bool
}

// planAudit lists the files of tree in scope and splits them into slices.
// It only calls git and reads the module map; it sends nothing.
func planAudit(ctx context.Context, in auditPlanInput) (*auditPlan, error) {
	plan := &auditPlan{Base: in.base, Tree: in.tree, MaxBytes: in.budget.bytes, MaxFiles: in.budget.files,
		ByExtension: []auditCount{}, ByDirectory: []auditCount{}, Slices: []auditSlice{}}
	exclude, hasCheck, err := reposize.WorkingExclude(in.root)
	if err != nil {
		plan.ConfigError = err.Error()
	}
	plan.Exclude, plan.HasCheck = exclude, hasCheck

	files, err := auditTreeFiles(in.root, in.tree, in.pathspecs)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 && len(in.pathspecs) > 0 {
		return nil, fmt.Errorf("no tracked file is under %s", strings.Join(in.pathspecs, ", "))
	}
	names := make([]string, len(files))
	for i, file := range files {
		names[i] = file.path
	}
	excluded, err := reposize.ExcludedPaths(ctx, in.root, in.tree, names)
	if err != nil {
		return nil, err
	}
	if len(in.exclude) > 0 {
		matched, err := reposize.MatchPatterns(ctx, names, in.exclude)
		if err != nil {
			return nil, err
		}
		for name := range matched {
			excluded[name] = true
		}
	}
	text, err := auditTextLines(in.root, in.tree, in.pathspecs)
	if err != nil {
		return nil, err
	}
	generated, err := auditGenerated(in.root, names)
	if err != nil {
		return nil, err
	}
	var kept []auditFile
	var skipped []auditSkipped
	var excludedNames []string
	for _, file := range files {
		lines, isText := text[file.path]
		top, _, _ := strings.Cut(file.path, "/")
		reason := ""
		switch {
		case excluded[file.path]:
			plan.ExcludedFiles++
			plan.ExcludedBytes += file.bytes
			excludedNames = append(excludedNames, file.path)
			continue
		case top == ".slopcop" || top == ".bifrost" || path.Base(file.path) == ".bifrostignore":
			// The files that steer a check are read from the change, never
			// analysed as code.
			reason = auditSkipConfig
		case generated[file.path]:
			reason = auditSkipGenerated
		case !isText:
			reason = auditSkipBinary
		case file.bytes > gitx.MaxCheckDataBytes || file.bytes > in.budget.bytes:
			reason = auditSkipLarge
		}
		if reason != "" {
			skipped = append(skipped, auditSkipped{Path: file.path, Bytes: file.bytes, Reason: reason})
			continue
		}
		file.lines = lines
		kept = append(kept, file)
	}
	plan.SkippedFiles = len(skipped)
	sort.SliceStable(skipped, func(i, j int) bool { return skipped[i].Bytes > skipped[j].Bytes })
	if len(skipped) > auditSkippedListed {
		skipped = skipped[:auditSkippedListed]
	}
	plan.Skipped = skipped
	plan.EmbeddedExcluded = auditEmbeddedExcluded(in.root, in.tree, excludedNames, kept)
	for _, file := range kept {
		plan.Files++
		plan.Bytes += file.bytes
		plan.Lines += file.lines
	}
	plan.ByExtension = auditBreakdown(kept, func(file auditFile) string {
		if ext := strings.ToLower(path.Ext(file.path)); ext != "" {
			return ext
		}
		return "(none)"
	}, false)
	plan.ByDirectory = auditBreakdown(kept, func(file auditFile) string {
		if top, _, nested := strings.Cut(file.path, "/"); nested {
			return top
		}
		return "(root)"
	}, true)

	modules, mapPath, err := loadAuditModules(in.root, in.modules)
	if err != nil {
		return nil, err
	}
	plan.ModuleMap = mapPath
	pieces, unmapped, err := auditPieces(kept, modules, in.budget)
	if err != nil {
		return nil, err
	}
	if modules != nil {
		count := len(unmapped)
		plan.UnmappedFiles = &count
		plan.Unmapped = unmapped
	}
	plan.Slices = packAuditSlices(pieces, in.budget, in.verbose)
	plan.Checks = len(plan.Slices)
	return plan, nil
}

// auditTreeFiles lists the regular files of tree, under pathspecs when given.
// Symbolic links and submodules are not files the service audits.
func auditTreeFiles(root, tree string, pathspecs []string) ([]auditFile, error) {
	args := []string{"ls-tree", "-r", "-l", "-z", tree}
	if len(pathspecs) > 0 {
		args = append(append(args, "--"), pathspecs...)
	}
	out, err := gitx.RunBytes(root, nil, args...)
	if err != nil {
		return nil, err
	}
	var files []auditFile
	for _, entry := range bytes.Split(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, name, ok := strings.Cut(string(entry), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 || fields[1] != "blob" || !strings.HasPrefix(fields[0], "100") {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			continue
		}
		files = append(files, auditFile{path: name, bytes: size, blob: fields[2]})
	}
	return files, nil
}

// auditTextLines maps each text file of tree to its line count. A file git
// calls binary by its content is absent. The repository's own attributes are
// left out of that judgement, as a check leaves them out: a .gitattributes
// line marking source `binary` or `-diff` must not keep it from the audit.
func auditTextLines(root, tree string, pathspecs []string) (map[string]int, error) {
	// The empty tree, in whichever object format the repository uses.
	empty, err := gitx.Run(root, "mktree")
	if err != nil {
		return nil, err
	}
	args := []string{"-c", "core.quotePath=false", "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", empty, tree, "--"}
	for _, name := range pathspecs {
		args = append(args, ":(literal)"+name)
	}
	out, err := gitx.RunWithoutRepoAttributes(root, args...)
	if err != nil {
		return nil, err
	}
	lines := map[string]int{}
	for _, entry := range bytes.Split(out, []byte{0}) {
		parts := strings.SplitN(string(entry), "\t", 3)
		if len(parts) != 3 || parts[0] == "-" {
			continue
		}
		added, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		lines[parts[2]] = added
	}
	return lines, nil
}

// auditGenerated is the set of paths the repository's .gitattributes mark
// linguist-generated or linguist-vendored.
func auditGenerated(root string, paths []string) (map[string]bool, error) {
	generated := map[string]bool{}
	if len(paths) == 0 {
		return generated, nil
	}
	input := []byte(strings.Join(paths, "\x00") + "\x00")
	out, err := gitx.RunInput(root, nil, input, "check-attr", "-z", "--stdin", "linguist-generated", "linguist-vendored")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		if value := fields[i+2]; value == "set" || value == "true" {
			generated[fields[i]] = true
		}
	}
	return generated, nil
}

// auditBreakdown groups files by key and returns the largest groups, most
// bytes first. With patterns, each group is a top-level directory and gets
// the [check] exclude line that would leave it out.
func auditBreakdown(files []auditFile, key func(auditFile) string, patterns bool) []auditCount {
	groups := map[string]*auditCount{}
	for _, file := range files {
		name := key(file)
		group := groups[name]
		if group == nil {
			group = &auditCount{Path: name}
			if patterns && name != "(root)" {
				group.Pattern = reposize.Pattern(name, true)
			}
			groups[name] = group
		}
		group.Files++
		group.Bytes += file.bytes
	}
	result := make([]auditCount, 0, len(groups))
	for _, group := range groups {
		result = append(result, *group)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Bytes != result[j].Bytes {
			return result[i].Bytes > result[j].Bytes
		}
		return result[i].Path < result[j].Path
	})
	if len(result) > auditListed {
		result = result[:auditListed]
	}
	return result
}

// loadAuditModules reads the module map: the file named, else the
// repository's own. It is data, never instructions. No map is nil.
func loadAuditModules(root, named string) ([]auditModule, string, error) {
	file, shown := named, named
	if file == "" {
		file, shown = filepath.Join(root, filepath.FromSlash(auditModulesPath)), auditModulesPath
		info, err := os.Lstat(file)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
			return nil, "", nil
		}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "", fmt.Errorf("read the module map: %w", err)
	}
	var document struct {
		Modules []auditModule `json:"modules"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		// A bare list is accepted too.
		if listErr := json.Unmarshal(data, &document.Modules); listErr != nil {
			return nil, "", fmt.Errorf("%s does not parse: %v", shown, err)
		}
	}
	if len(document.Modules) == 0 {
		return nil, "", fmt.Errorf("%s names no modules", shown)
	}
	for i, module := range document.Modules {
		if strings.TrimSpace(module.Name) == "" || len(module.Paths) == 0 {
			return nil, "", fmt.Errorf("%s: module %d needs a name and paths", shown, i+1)
		}
	}
	return document.Modules, shown, nil
}

// auditMatcher reports whether a path belongs to a module.
type auditMatcher struct {
	prefixes []string
	globs    []*regexp.Regexp
}

func newAuditMatcher(patterns []string) auditMatcher {
	var matcher auditMatcher
	for _, pattern := range patterns {
		pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
		if pattern == "" {
			continue
		}
		matcher.prefixes = append(matcher.prefixes, strings.TrimSuffix(pattern, "/"))
		if strings.ContainsAny(pattern, "*?") {
			quoted := regexp.QuoteMeta(pattern)
			quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
			quoted = strings.ReplaceAll(quoted, `\?`, `.`)
			matcher.globs = append(matcher.globs, regexp.MustCompile(`^`+quoted+`$`))
		}
	}
	return matcher
}

func (m auditMatcher) match(name string) bool {
	for _, prefix := range m.prefixes {
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return true
		}
	}
	for _, glob := range m.globs {
		if glob.MatchString(name) {
			return true
		}
	}
	return false
}

// auditPiece is a run of files that fits one slice and stays together.
type auditPiece struct {
	label  string
	module *auditModule
	files  []auditFile
}

// auditPieces groups the files into pieces that each fit the budget: a
// module's files, then the files no module matched by top-level directory.
// A file belongs to the first module that matches it. A group over the
// budget is split along its directories, and by file where one directory
// alone is over it.
func auditPieces(files []auditFile, modules []auditModule, budget auditBudget) ([]auditPiece, []string, error) {
	if budget.files < 1 || budget.bytes < 1 {
		return nil, nil, errors.New("the working-tree change alone fills a check's budget, so no file can be audited beside it; commit and push the change first")
	}
	matchers := make([]auditMatcher, len(modules))
	for i, module := range modules {
		matchers[i] = newAuditMatcher(module.Paths)
	}
	byModule := make([][]auditFile, len(modules))
	byDirectory := map[string][]auditFile{}
	var unmapped []string
	for _, file := range files {
		placed := false
		for i := range modules {
			if matchers[i].match(file.path) {
				byModule[i] = append(byModule[i], file)
				placed = true
				break
			}
		}
		if placed {
			continue
		}
		unmapped = append(unmapped, file.path)
		top, _, nested := strings.Cut(file.path, "/")
		if !nested {
			top = "(root)"
		}
		byDirectory[top] = append(byDirectory[top], file)
	}
	var pieces []auditPiece
	add := func(label string, module *auditModule, group []auditFile) {
		sort.Slice(group, func(i, j int) bool { return group[i].path < group[j].path })
		for _, part := range splitAuditFiles(group, 1, budget) {
			pieces = append(pieces, auditPiece{label: label, module: module, files: part})
		}
	}
	for i := range modules {
		if len(byModule[i]) > 0 {
			add(modules[i].Name, &modules[i], byModule[i])
		}
	}
	directories := make([]string, 0, len(byDirectory))
	for name := range byDirectory {
		directories = append(directories, name)
	}
	sort.Strings(directories)
	for _, name := range directories {
		add(name, nil, byDirectory[name])
	}
	sort.Strings(unmapped)
	return pieces, unmapped, nil
}

// splitAuditFiles splits sorted files that are over the budget into runs that
// fit: by the directory depth components deep, deeper where a directory is
// still over, and by file where the files share one directory.
func splitAuditFiles(files []auditFile, depth int, budget auditBudget) [][]auditFile {
	if budget.fits(files) {
		return [][]auditFile{files}
	}
	key := func(file auditFile) string {
		parts := strings.Split(path.Dir(file.path), "/")
		if len(parts) > depth {
			parts = parts[:depth]
		}
		return strings.Join(parts, "/")
	}
	var groups [][]auditFile
	deeper := false
	last := ""
	for i, file := range files {
		name := key(file)
		if i == 0 || name != last {
			groups = append(groups, nil)
			last = name
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], file)
		if strings.Count(path.Dir(file.path), "/")+1 > depth {
			deeper = true
		}
	}
	if len(groups) == 1 && !deeper {
		return chunkAuditFiles(files, budget)
	}
	var result [][]auditFile
	for _, group := range groups {
		result = append(result, splitAuditFiles(group, depth+1, budget)...)
	}
	return result
}

// chunkAuditFiles cuts files into consecutive runs that each fit the budget.
// Every file fits on its own: planAudit skips one that does not.
func chunkAuditFiles(files []auditFile, budget auditBudget) [][]auditFile {
	var result [][]auditFile
	var current []auditFile
	for _, file := range files {
		if len(current) > 0 && !budget.fits(append(current[:len(current):len(current)], file)) {
			result = append(result, current)
			current = nil
		}
		current = append(current, file)
	}
	if len(current) > 0 {
		result = append(result, current)
	}
	return result
}

// packAuditSlices groups the pieces, in order, into slices. Two packings
// are tried. First fit puts each piece in the first slice it fits in, so a
// small module or directory fills the room an earlier slice left instead of
// costing a check of its own. Filling cuts pieces at file boundaries to pack
// every slice to the budget, which along module lines can save a check first
// fit cannot. The one with fewer slices wins; first fit, which keeps each
// piece whole, wins a tie.
func packAuditSlices(pieces []auditPiece, budget auditBudget, verbose bool) []auditSlice {
	packed := firstFitAuditPieces(pieces, budget)
	if filled := fillAuditPieces(pieces, budget); len(filled) < len(packed) {
		packed = filled
	}
	slices := make([]auditSlice, len(packed))
	for i, group := range packed {
		slices[i] = newAuditSlice(i+1, group, verbose)
	}
	return slices
}

// auditBudgetOf is the room files take.
func auditBudgetOf(files []auditFile) auditBudget {
	used := auditBudget{files: len(files)}
	for _, file := range files {
		used.bytes += file.bytes
	}
	return used
}

// firstFitAuditPieces puts each piece in the first slice with room for it.
// Every piece fits a slice on its own: auditPieces split the larger ones.
func firstFitAuditPieces(pieces []auditPiece, budget auditBudget) [][]auditPiece {
	var slices [][]auditPiece
	var used []auditBudget
	for _, piece := range pieces {
		size := auditBudgetOf(piece.files)
		placed := false
		for i := range slices {
			if used[i].files+size.files <= budget.files && used[i].bytes+size.bytes <= budget.bytes {
				slices[i] = append(slices[i], piece)
				used[i].files += size.files
				used[i].bytes += size.bytes
				placed = true
				break
			}
		}
		if !placed {
			slices = append(slices, []auditPiece{piece})
			used = append(used, size)
		}
	}
	return slices
}

// fillAuditPieces fills each slice to the budget with the pieces' files in
// order, cutting a piece where the slice is full.
func fillAuditPieces(pieces []auditPiece, budget auditBudget) [][]auditPiece {
	var slices [][]auditPiece
	var used auditBudget
	for _, piece := range pieces {
		rest := piece.files
		for len(rest) > 0 {
			taken := 0
			var bytes int64
			for taken < len(rest) && used.files+taken+1 <= budget.files && used.bytes+bytes+rest[taken].bytes <= budget.bytes {
				bytes += rest[taken].bytes
				taken++
			}
			if taken == 0 || len(slices) == 0 {
				// The slice is full, or there is none yet.
				slices = append(slices, nil)
				used = auditBudget{}
				if taken == 0 {
					continue
				}
			}
			last := len(slices) - 1
			slices[last] = append(slices[last], auditPiece{label: piece.label, module: piece.module, files: rest[:taken]})
			used.files += taken
			used.bytes += bytes
			rest = rest[taken:]
		}
	}
	return slices
}

var auditSlugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// auditSlugMax bounds the part of a slice name after its number.
const auditSlugMax = 40

// auditSlug is a name part made of lowercase letters, digits and dashes.
func auditSlug(name string) string {
	return strings.Trim(auditSlugUnsafe.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

// auditSliceLabel is what a file is called in a slice's name: its module,
// else its directory two levels deep, so a slice of `internal/` says which
// part of it.
func auditSliceLabel(piece auditPiece, file auditFile) string {
	if piece.module != nil {
		return piece.module.Name
	}
	dir := path.Dir(file.path)
	if dir == "." {
		return "root"
	}
	if parts := strings.Split(dir, "/"); len(parts) > 2 {
		dir = strings.Join(parts[:2], "/")
	}
	return dir
}

// newAuditSlice names a slice after its position and the module or directory
// that holds most of its bytes, adding the next one when the first holds
// less than half, and says which modules and directories it covers.
func newAuditSlice(number int, pieces []auditPiece, verbose bool) auditSlice {
	var files []auditFile
	weight := map[string]int64{}
	var total int64
	for _, piece := range pieces {
		files = append(files, piece.files...)
		for _, file := range piece.files {
			// An empty file still counts, so a slice of them gets a name.
			weight[auditSliceLabel(piece, file)] += file.bytes + 1
			total += file.bytes + 1
		}
	}
	labels := make([]string, 0, len(weight))
	for label := range weight {
		labels = append(labels, label)
	}
	sort.Slice(labels, func(i, j int) bool {
		if weight[labels[i]] != weight[labels[j]] {
			return weight[labels[i]] > weight[labels[j]]
		}
		return labels[i] < labels[j]
	})
	slug := auditSlug(labels[0])
	if len(labels) > 1 && weight[labels[0]]*2 < total {
		if next := auditSlug(labels[1]); next != "" && len(slug)+len("-and-")+len(next) <= auditSlugMax {
			slug += "-and-" + next
		}
	}
	if len(slug) > auditSlugMax {
		slug = strings.Trim(slug[:auditSlugMax], "-")
	}
	if slug == "" {
		slug = "files"
	}
	slice := auditSlice{Name: fmt.Sprintf("%02d-%s", number, slug)}
	seen := map[string]bool{}
	for _, piece := range pieces {
		if piece.module != nil && !seen[piece.module.Name] {
			seen[piece.module.Name] = true
			slice.Modules = append(slice.Modules, auditModuleRef{Name: piece.module.Name, Description: piece.module.Description})
		}
	}
	for _, file := range files {
		slice.Files++
		slice.Bytes += file.bytes
		slice.Lines += file.lines
		slice.paths = append(slice.paths, file.path)
	}
	sort.Strings(slice.paths)
	slice.contents = auditContentsDigest(files)
	slice.Directories = auditBreakdown(files, func(file auditFile) string {
		parts := strings.Split(path.Dir(file.path), "/")
		if len(parts) > 2 {
			parts = parts[:2]
		}
		if dir := strings.Join(parts, "/"); dir != "." {
			return dir
		}
		return "(root)"
	}, false)
	if verbose {
		slice.Paths = slice.paths
	}
	return slice
}
