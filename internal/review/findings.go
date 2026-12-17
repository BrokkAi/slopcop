package review

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Finding is one finding a reviewer reported, parsed from its reply. The
// rubric asks for `- [Pn] title path:start-end` followed by a paragraph;
// reviewers mostly follow it but vary the punctuation, so the parse is
// lenient and keeps whatever it cannot place in Message.
type Finding struct {
	// ID names the finding for `slopcop override <rv-id>`: FindingIDPrefix and a hash
	// of its path, title and message, so every reviewer that reports the same
	// text gives it the same id, and a moved line keeps it. A finding merged
	// from several reviewers has the id of the first reviewer's.
	ID string `json:"id"`
	// Reviewer is the Name of the reviewer that reported the finding: the
	// first of Reviewers for a merged one.
	Reviewer string `json:"reviewer"`
	// Reviewers names, in reviewer order, every reviewer that made the
	// finding's point, when more than one did: the review shows their
	// findings as this one, with the first reviewer's text and the most
	// urgent priority. It is empty for a finding one reviewer reported.
	Reviewers []string `json:"reviewers,omitempty"`
	// AlsoReported is, for a finding merged from several reviewers, each
	// other reviewer's finding as it wrote it, in reviewer order. Two
	// reviewers may word one bug differently, or, rarely, the merge may join
	// two bugs at the same lines: their text is kept either way.
	AlsoReported []ReviewerFinding `json:"alsoReported,omitempty"`
	// Priority is the reviewer's tag, "P0" (most urgent) to "P3". It is
	// empty when the reviewer did not tag the finding.
	Priority string `json:"priority,omitempty"`
	// Path is the repository-relative file the finding names, if any.
	Path string `json:"path,omitempty"`
	// StartLine and EndLine are the line range after Path; EndLine equals
	// StartLine for a single line. Both are nil without a location.
	StartLine *int   `json:"startLine,omitempty"`
	EndLine   *int   `json:"endLine,omitempty"`
	Title     string `json:"title"`
	// Message is the reviewer's explanation, joined into one paragraph.
	Message string `json:"message,omitempty"`
	// Malformed is set when the reply had no `- [Pn] ...` finding to parse,
	// so Title and Message are the reply's first line and the rest as
	// written, with no priority or location. Read the reviewer's Text.
	Malformed bool `json:"malformed,omitempty"`
	// Category and API are the reviewer's tags, from the `Tags:` line the
	// rubric asks for at the end of every finding; either is empty when the
	// reviewer left it out. Category is one of FindingCategories. They are only
	// sent to a workspace that tracks reviews: they are not stored, printed in
	// a report, or part of the finding's id.
	Category string `json:"-"`
	API      string `json:"-"`
}

// ReviewerFinding is one reviewer's own finding within a merged Finding: the
// file is the merged finding's.
type ReviewerFinding struct {
	Reviewer  string `json:"reviewer"`
	ID        string `json:"id"`
	Priority  string `json:"priority,omitempty"`
	StartLine *int   `json:"startLine,omitempty"`
	EndLine   *int   `json:"endLine,omitempty"`
	Title     string `json:"title"`
	Message   string `json:"message,omitempty"`
}

// FindingCategories is the closed list of category tags the rubric offers.
// A reviewer's other values are dropped.
var FindingCategories = []string{
	"api-misuse", "compatibility", "concurrency", "correctness", "data-loss",
	"error-handling", "input-validation", "performance", "resource-leak", "security",
}

var (
	// findingStart matches a list item whose text begins with a priority
	// tag, optionally in bold: "- [P1] ...", "1. **[P2] ...".
	findingStart = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\*\*|__)?\[(P[0-3])\]\s*(.*)$`)
	// quotedLocation matches a path:line or path:start-end in backticks,
	// where the path may hold any character, spaces and brackets included.
	quotedLocation = regexp.MustCompile("`([^`\\n]+?):(\\d+)(?:\\s*[-–]\\s*(\\d+))?`")
	// bareLocation matches one outside backticks. Brackets and parentheses
	// are allowed after the first slash, as in `app/[id]/page.tsx` or
	// `app/(admin)/page.tsx`, so a markdown link such as
	// `[AGENTS.md:15](...)` still yields `AGENTS.md`. The rubric asks for
	// backticks, which quotedLocation reads exactly; this is the fallback.
	bareLocation = regexp.MustCompile(`(?:^|[\s(\[])([\p{L}\p{N}_@+.\-]+(?:/[\p{L}\p{N}_@+.\-\[\]()]+)*):(\d+)(?:\s*[-–]\s*(\d+))?`)
	// tagLead matches the line closing a finding, "Tags: category=resource-leak
	// api=tokio::fs::File", up to its fields: the rubric asks for it plain,
	// and this also takes it in bold or code, or as a list item.
	tagLead = regexp.MustCompile("(?i)^\\s*(?:[-+*]\\s+)?([`*_]*)tags([`*_]*)\\s*:([`*_]*)\\s*(.*?)\\s*$")
	// categoryField and apiField find the two fields in a tag line, in either
	// order and with = or :. The API runs to the end of what is left, so it
	// may hold spaces, as in `std::map<K, V>`.
	categoryField = regexp.MustCompile("(?i)\\bcategory\\s*[=:]\\s*[`*_]*([a-z0-9-]+)[`*_]*")
	apiField      = regexp.MustCompile(`(?i)\bapi\s*[=:]\s*(.*)$`)
	// tagSeparators is what may be left of a tag line once its fields are
	// taken: anything else makes it prose.
	tagSeparators = regexp.MustCompile("^[\\s,;`*_]*$")
	// ownTagLine matches a field on a line of its own, "Category: correctness"
	// or "**API:** os.File", which some reviewers write instead of a tag line.
	ownTagLine = regexp.MustCompile("(?i)^\\s*(?:[-+*]\\s+)?([`*_]*)(category|api)([`*_]*)\\s*[=:]([`*_]*)\\s*(.*?)\\s*$")
)

// ParseFindings splits one reviewer's reply into findings. A reply that has
// text but no tagged list item is one Malformed finding holding the whole
// reply, so a reviewer that reported findings never counts as zero. changed
// holds the paths the review covered; an unquoted location that ends a path
// with spaces in it, such as `File.go:12` of `src/My File.go:12`, is widened
// to the changed path it ends. It may be nil.
func ParseFindings(reviewer, text string, changed map[string]bool) []Finding {
	var findings []Finding
	var body []string
	// open says the last finding's body is still being read; a second
	// pass's mark closes it before the next finding does.
	open := false
	flush := func() {
		if !open {
			return
		}
		open = false
		last := &findings[len(findings)-1]
		body, last.Category, last.API = splitTags(body)
		last.Message = joinParagraph(append([]string{last.Message}, body...))
		body = nil
	}
	// After a second pass's mark, untagged lines are that reply's own: a
	// preface when a tagged finding follows, as before the first finding of
	// any reply, and one malformed finding when none does.
	marked := false
	var loose []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == secondPassMark {
			flush()
			marked, loose = true, nil
			continue
		}
		match := findingStart.FindStringSubmatch(line)
		if match == nil {
			if marked {
				loose = append(loose, line)
			} else if open {
				body = append(body, line)
			}
			continue
		}
		marked = false
		flush()
		findings = append(findings, headerFinding(reviewer, match[1], match[2], changed))
		open = true
	}
	flush()
	if marked {
		if title, rest := firstLine(strings.Join(loose, "\n")); title != "" {
			findings = append(findings, Finding{Reviewer: reviewer, Title: title, Message: joinParagraph(rest), Malformed: true})
		}
	}
	if len(findings) == 0 {
		if title, rest := firstLine(text); title != "" {
			findings = append(findings, Finding{Reviewer: reviewer, Title: title, Message: joinParagraph(rest), Malformed: true})
		}
	}
	seen := map[string]int{}
	for i := range findings {
		findings[i].Path = relativeToChange(findings[i].Path, changed)
		// The same text twice in one reply is two findings at two places:
		// the second and later get ids of their own, so each can be named.
		// Whether a later finding repeats an overridden one is decided by its
		// place as well, not by these ids alone.
		id := findingID(findings[i], 0)
		seen[id]++
		if n := seen[id]; n > 1 {
			id = findingID(findings[i], n)
		}
		findings[i].ID = id
	}
	return findings
}

// splitTags takes the tag line off the end of a finding's body: a `Tags:`
// line, or a `Category:` line with or without an `API:` line beside it. A
// body that ends in anything else comes back as it was. An unknown category
// is dropped, and the line still does not join the message.
func splitTags(body []string) (rest []string, category, api string) {
	last := len(body) - 1
	for last >= 0 && strings.TrimSpace(body[last]) == "" {
		last--
	}
	if last < 0 {
		return body, "", ""
	}
	if category, api, ok := tagFields(body[last]); ok {
		return body[:last], category, api
	}
	return ownTagLines(body[:last+1])
}

// tagFields reads one `Tags:` line. ok is false for any other line, and for
// one that names neither field or holds more than the fields.
func tagFields(line string) (category, api string, ok bool) {
	lead := tagLead.FindStringSubmatch(line)
	if lead == nil {
		return "", "", false
	}
	// The category splits the line in two. An API before it ends at the
	// separator in front of the category; one after it runs to the end of the
	// line, separators and all, as in C++'s `operator,`.
	// Without a category, the API runs to the end of the line.
	before, after, found := unwrapTagLine(lead[1], lead[2]+lead[3], lead[4]), "", false
	if m := categoryField.FindStringSubmatchIndex(before); m != nil {
		category, found = knownCategory(before[m[2]:m[3]]), true
		before, after = before[:m[0]], before[m[1]:]
	}
	if m := apiField.FindStringSubmatchIndex(before); m != nil {
		api = strings.TrimSpace(before[m[2]:m[3]])
		if found {
			api = strings.TrimRight(api, ",; ")
		}
		found, before = true, before[:m[0]]
	} else if m := apiField.FindStringSubmatchIndex(after); m != nil {
		api, found = strings.TrimSpace(after[m[2]:m[3]]), true
		after = after[:m[0]]
	}
	if !found || !tagSeparators.MatchString(before+after) {
		return "", "", false
	}
	return category, api, true
}

// ownTagLines takes a `Category:` line, and an `API:` line before or after
// it, off the end of body. A known category is required, so a closing
// sentence that happens to start with "API:" stays in the message.
func ownTagLines(body []string) (rest []string, category, api string) {
	end, fields := len(body), map[string]string{}
	for end > 0 && len(fields) < 2 {
		m := ownTagLine.FindStringSubmatch(body[end-1])
		if m == nil {
			break
		}
		key := strings.ToLower(m[2])
		if _, twice := fields[key]; twice {
			break
		}
		fields[key] = unwrapTagLine(m[1], m[3]+m[4], m[5])
		end--
	}
	category = knownCategory(strings.Trim(fields["category"], "`*_ "))
	if category == "" {
		return body, "", ""
	}
	return body[:end], category, strings.TrimSpace(fields["api"])
}

// knownCategory is value, lowercased, when it is one of FindingCategories,
// and empty otherwise.
func knownCategory(value string) string {
	value = strings.ToLower(value)
	if slices.Contains(FindingCategories, value) {
		return value
	}
	return ""
}

// unwrapTagLine takes off the end of rest the bold or code mark that closes
// a line written whole in it, as in "**Tags: category=security**": one the
// line opened with before its key and did not close after it. Any other
// mark is part of the value, as in `Integer#**` or `__init__`.
func unwrapTagLine(open, closed, rest string) string {
	for _, mark := range []string{"**", "__", "`"} {
		if strings.Contains(open, mark) && !strings.Contains(closed, mark) && strings.HasSuffix(rest, mark) {
			return strings.TrimSpace(strings.TrimSuffix(rest, mark))
		}
	}
	return rest
}

// relativeToChange turns an absolute path that ends with exactly one
// changed path into that repository-relative path: a reviewer is told the
// repository root and may cite a file under it, from whichever worktree it
// ran in. When several changed paths fit, as `setup.sh` and `tools/setup.sh`
// both fit `/tmp/tools/setup.sh`, the root alone could tell which is meant,
// so the path is left as it is. So is any other path.
func relativeToChange(path string, changed map[string]bool) string {
	slashed := filepath.ToSlash(path)
	if !filepath.IsAbs(path) && !strings.HasPrefix(slashed, "/") {
		return path
	}
	match := ""
	for p := range changed {
		if strings.HasSuffix(slashed, "/"+p) {
			if match != "" {
				return path
			}
			match = p
		}
	}
	if match == "" {
		return path
	}
	return match
}

// FindingIDPrefix starts every review finding id, telling it apart from the
// UUID of a hosted static finding, which `slopcop ignore` takes.
const FindingIDPrefix = "rv-"

// findingIDPattern is the shape of a review finding id.
var findingIDPattern = regexp.MustCompile(`^` + FindingIDPrefix + `[0-9a-f]{12}$`)

// IsFindingID reports whether id has the shape of a review finding id.
func IsFindingID(id string) bool { return findingIDPattern.MatchString(id) }

// findingID hashes what a finding says and where, without its reviewer,
// priority or lines. Case and runs of white space do not count. occurrence
// tells apart the second and later findings with the same text in one
// reply; it is 0 for the first.
func findingID(f Finding, occurrence int) string {
	normal := func(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }
	title := f.Title
	if !f.Malformed {
		// A malformed finding's title is a line of the reply as written.
		title = legacyTitle(title)
	}
	key := strings.TrimPrefix(f.Path, "./") + "\x00" + normal(title) + "\x00" + normal(f.Message)
	if occurrence > 0 {
		key += "\x00" + strconv.Itoa(occurrence)
	}
	sum := sha256.Sum256([]byte(key))
	return FindingIDPrefix + hex.EncodeToString(sum[:6])
}

// headerFinding parses the text after a priority tag: the title, then the
// location, then possibly the start of the explanation.
func headerFinding(reviewer, priority, header string, changed map[string]bool) Finding {
	finding := Finding{Reviewer: reviewer, Priority: priority}
	loc := firstLocation(header)
	if loc == nil {
		finding.Title = trimDecoration(header)
		return finding
	}
	widenToChangedPath(header, loc, changed)
	finding.Path = strings.TrimPrefix(header[loc[2]:loc[3]], "./")
	start, _ := strconv.Atoi(header[loc[4]:loc[5]])
	end := start
	if loc[6] >= 0 {
		if n, err := strconv.Atoi(header[loc[6]:loc[7]]); err == nil && n >= start {
			end = n
		}
	}
	finding.StartLine, finding.EndLine = &start, &end
	finding.Title = trimDecoration(header[:loc[0]])
	finding.Message = strings.TrimLeft(header[loc[1]:], " \t`*_)]:;,.—–-")
	return finding
}

// widenToChangedPath moves the start of a location's path left over the
// words before it to the longest changed path it ends, so a path with spaces
// is not cut to its last word even when that word is itself a changed path.
// loc's path and match start move together.
func widenToChangedPath(header string, loc []int, changed map[string]bool) {
	if len(changed) == 0 {
		return
	}
	for start := 0; start < loc[2]; start++ {
		if start > 0 && header[start-1] != ' ' && header[start-1] != '\t' {
			continue
		}
		path := strings.TrimLeft(header[start:loc[3]], " \t`*_([—–-")
		if changed[strings.TrimPrefix(path, "./")] {
			loc[2] = loc[3] - len(path)
			loc[0] = loc[2]
			return
		}
	}
}

// ChangedPaths reads the paths of a `git diff --numstat` listing, taking
// the new path of a rename.
func ChangedPaths(numstat string) map[string]bool {
	paths := map[string]bool{}
	for _, line := range strings.Split(numstat, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || fields[2] == "" {
			continue
		}
		path := fields[2]
		if unquoted, err := strconv.Unquote(path); err == nil && strings.HasPrefix(path, `"`) {
			path = unquoted
		}
		paths[renamedTo(path)] = true
	}
	return paths
}

// renamedTo is the new path of a numstat rename, `old => new` or
// `dir/{old => new}/file`, and path itself otherwise.
func renamedTo(path string) string {
	openBrace, closeBrace := strings.Index(path, "{"), strings.LastIndex(path, "}")
	if openBrace >= 0 && closeBrace > openBrace {
		if _, after, ok := strings.Cut(path[openBrace+1:closeBrace], " => "); ok {
			joined := path[:openBrace] + after + path[closeBrace+1:]
			return strings.TrimPrefix(strings.ReplaceAll(joined, "//", "/"), "/")
		}
	}
	if _, after, ok := strings.Cut(path, " => "); ok {
		return after
	}
	return path
}

// firstLocation returns the submatch indexes of the earliest location in
// header, quoted or bare. Only the earliest counts: a later one is usually a
// rule citation in the explanation, not the place the finding is about. A
// bare candidate with no letter in its path, such as a time like 10:30, is
// passed over.
func firstLocation(header string) []int {
	var best []int
	consider := func(candidates [][]int) {
		for _, candidate := range candidates {
			if !strings.ContainsFunc(header[candidate[2]:candidate[3]], unicode.IsLetter) {
				continue
			}
			if best == nil || candidate[0] < best[0] {
				best = candidate
			}
			return
		}
	}
	consider(quotedLocation.FindAllStringSubmatchIndex(header, -1))
	consider(bareLocation.FindAllStringSubmatchIndex(header, -1))
	return best
}

// trimDecoration strips the separators and markdown reviewers put around a
// title or location: dashes, colons, brackets, bold markers, and a backtick
// with no partner. A backtick that closes or opens a code span in the title,
// as in "`port` panics on `u16`", stays.
func trimDecoration(s string) string {
	for {
		trimmed := strings.TrimSpace(trimDecorationWithout(s, "`"))
		if strings.Count(trimmed, "`")%2 == 1 {
			switch {
			case strings.HasSuffix(trimmed, "`"):
				trimmed = strings.TrimSuffix(trimmed, "`")
			case strings.HasPrefix(trimmed, "`"):
				trimmed = strings.TrimPrefix(trimmed, "`")
			}
		}
		if trimmed == s {
			return s
		}
		s = trimmed
	}
}

// legacyTitle is a title as releases before balanced backticks trimmed it,
// every backtick at either end included. A finding's id hashes it, so the id
// of a finding, and of every override made before, does not change.
func legacyTitle(s string) string { return trimDecorationWithout(s, "") }

// trimDecorationWithout is the trim of every decoration but keep.
func trimDecorationWithout(s, keep string) string {
	cut := " \t`*_()[]:;,.—–-"
	if keep != "" {
		cut = strings.ReplaceAll(cut, keep, "")
	}
	s = strings.TrimSpace(s)
	for {
		trimmed := strings.Trim(s, cut)
		trimmed = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(trimmed), " in"))
		trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, " at"))
		if trimmed == s {
			return s
		}
		s = trimmed
	}
}

// joinParagraph joins non-blank lines with single spaces.
func joinParagraph(lines []string) string {
	var parts []string
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, " ")
}

// firstLine returns the first non-blank line of text and the lines after it.
func firstLine(text string) (string, []string) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			return line, lines[i+1:]
		}
	}
	return "", nil
}

// Findings parses the replies of every reviewer that reported findings, in
// reviewer order, with the findings of different reviewers that make the same
// point merged into one, leaving out each finding that matched a finding
// override.
func (v Verdict) Findings() []Finding {
	findings := []Finding{}
	for _, group := range v.openGroups() {
		findings = append(findings, mergeGroup(group))
	}
	return findings
}

// openGroups are the groups of Findings, each with every reviewer's finding
// in it as its reply has it: those of each group no override left out.
func (v Verdict) openGroups() [][]Finding {
	left := overriddenInstances(v.Overridden)
	var open [][]Finding
	for _, group := range groupFindings(v.parsed()) {
		if rest := slices.DeleteFunc(slices.Clone(group), func(f Finding) bool { return left[f.instance()] }); len(rest) > 0 {
			open = append(open, rest)
		}
	}
	return open
}

// instance names one reported finding: two reviewers may give findings at
// different places the same id, but one reply never repeats an id.
func (f Finding) instance() string { return f.Reviewer + "\x00" + f.ID }

// instances names every reviewer's finding that f, merged or not, holds.
func (f Finding) instances() []string {
	names := []string{f.instance()}
	for _, also := range f.AlsoReported {
		names = append(names, also.Reviewer+"\x00"+also.ID)
	}
	return names
}

// overriddenInstances names every reviewer's finding an override left out.
func overriddenInstances(overridden []OverriddenFinding) map[string]bool {
	left := map[string]bool{}
	for _, o := range overridden {
		for _, name := range o.instances() {
			left[name] = true
		}
	}
	return left
}

// reported is every finding the reviewers reported, overridden or not, with
// those of different reviewers that make the same point merged.
func (v Verdict) reported() []Finding {
	findings := []Finding{}
	for _, group := range groupFindings(v.parsed()) {
		findings = append(findings, mergeGroup(group))
	}
	return findings
}

// parsed is every finding of every reviewer that reported findings, as each
// reply has it, before any merge.
func (v Verdict) parsed() []Finding {
	var findings []Finding
	changed := ChangedPaths(v.Capture.Numstat)
	for _, r := range v.Reviewers {
		if r.Status == StatusFindings {
			findings = append(findings, ParseFindings(r.Name, r.Text, changed)...)
		}
	}
	return findings
}

// shownAs maps the instance of each finding a reviewer reported to the
// finding the review shows for it: itself, or the merged finding of its group,
// or of the part of its group an override left out.
func (v Verdict) shownAs() map[string]Finding {
	shown := map[string]Finding{}
	for _, group := range v.openGroups() {
		merged := mergeGroup(group)
		for _, f := range group {
			shown[f.instance()] = merged
		}
	}
	for _, o := range v.Overridden {
		for _, name := range o.instances() {
			shown[name] = o.Finding
		}
	}
	return shown
}

// groupFindings groups the findings of different reviewers that make the
// same point, keeping the order of each group's first finding. findings are
// in reviewer order, so a group's first finding is its first reviewer's. A
// finding joins the group whose every finding it makes the same point as,
// and the closest such group when there are several. A group never holds two
// findings of one reviewer: a reviewer that reports two findings meant two.
func groupFindings(findings []Finding) [][]Finding {
	var groups [][]Finding
	for _, f := range findings {
		best, bestScore := -1, 0.0
		for i, group := range groups {
			if score, ok := joins(group, f); ok && score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			groups = append(groups, []Finding{f})
		} else {
			groups[best] = append(groups[best], f)
		}
	}
	return groups
}

// joins reports whether f, of another reviewer than every finding of group,
// makes the same point as each of them, with the lowest of their scores.
func joins(group []Finding, f Finding) (float64, bool) {
	lowest := 1.0
	for _, g := range group {
		if g.Reviewer == f.Reviewer {
			return 0, false
		}
		score, ok := sameReviewPoint(g, f)
		if !ok {
			return 0, false
		}
		lowest = min(lowest, score)
	}
	return lowest, true
}

// sameReviewPoint reports whether two findings of one review make the same
// point, by the rule an override or an earlier round's finding is matched
// with (samePoint), at a stricter place and a lower bar: the same file, at
// overlapping lines, with reviewMatch of their words in common. A finding
// without a file or lines, or a malformed one, is its own.
func sameReviewPoint(a, b Finding) (float64, bool) {
	if a.Malformed || b.Malformed || a.Path == "" || !samePath(a.Path, b.Path) || !rangesWithin(a, b, 0) {
		return 0, false
	}
	how, score := samePointAt(a, b, reviewMatch)
	return score, how != ""
}

// mergeGroup is the one finding a review shows for a group: the first
// reviewer's, with the most urgent priority of any, and, for a group of more
// than one, every reviewer that raised it and the other reviewers' findings
// as they wrote them.
func mergeGroup(group []Finding) Finding {
	merged := group[0]
	if len(group) == 1 {
		return merged
	}
	merged.Reviewers = nil
	merged.AlsoReported = nil
	for i, f := range group {
		merged.Reviewers = append(merged.Reviewers, f.Reviewer)
		if moreUrgent(f.Priority, merged.Priority) {
			merged.Priority = f.Priority
		}
		if i > 0 {
			merged.AlsoReported = append(merged.AlsoReported, ReviewerFinding{Reviewer: f.Reviewer, ID: f.ID, Priority: f.Priority, StartLine: f.StartLine, EndLine: f.EndLine, Title: f.Title, Message: f.Message})
		}
	}
	return merged
}

// moreUrgent reports whether priority a is more urgent than b: P0 is the
// most urgent, and no priority is the least.
func moreUrgent(a, b string) bool { return a != "" && (b == "" || a < b) }
