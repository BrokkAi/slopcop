package report

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/BrokkAi/slopcop/internal/largefiles"
)

// LargeFilesAdvice names the source files near or over the 1 MiB per-file size
// at which checks cover a file only in part, while splitting them is still a
// small job. It is empty for a nil report.
func LargeFilesAdvice(r *largefiles.Report) string {
	if r == nil || len(r.Files) == 0 {
		return ""
	}
	// r.Changed counts every changed file; r.Files names at most ten.
	changed, listedChanged := r.Changed, 0
	for _, f := range r.Files {
		if f.Changed {
			listedChanged++
		}
	}
	var out strings.Builder
	switch {
	case changed > 0:
		fmt.Fprintf(&out, "Large files: this change touches %s near or over %s, the size at which checks cover a file only in part:\n",
			plural(changed, "file"), roundBytes(r.Limit))
	default:
		fmt.Fprintf(&out, "Large files: %s in the repository %s %s or larger, near or over %s, the size at which checks cover a file only in part:\n",
			plural(r.Total, "source file"), verb(r.Total), roundBytes(r.Near), roundBytes(r.Limit))
	}
	// With changed files to name, the others are only counted.
	files := r.Files
	if changed > 0 {
		files = files[:listedChanged]
	}
	width := 0
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = printable(f.Path)
		width = max(width, utf8.RuneCountInString(names[i]))
	}
	shown := 0
	for i, f := range files {
		state := "near"
		if f.Over {
			state = "over"
		}
		fmt.Fprintf(&out, "  %s%s  %9s  %s\n", names[i], strings.Repeat(" ", width-utf8.RuneCountInString(names[i])), Bytes(f.Bytes), state)
		shown++
	}
	if rest := r.Total - shown; rest > 0 {
		if changed > shown {
			fmt.Fprintf(&out, "  ... and %d more: %d the change touches and %d elsewhere in the repository.\n", rest, changed-shown, r.Total-changed)
		} else if changed > 0 {
			fmt.Fprintf(&out, "  ... and %d more in the repository; --format json lists the largest.\n", rest)
		} else {
			fmt.Fprintf(&out, "  ... and %d more; --format json lists the largest.\n", rest)
		}
	}
	out.WriteString("Over 1 MiB, several analyzer rules skip a file, and reviewers that work from an export of the change read it only when the change touches it. Split these files, or open an issue to refactor them, before they grow.\n")
	return out.String()
}

// roundBytes is Bytes without a decimal for a whole number of units, as
// the limit is usually said.
func roundBytes(value int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if value >= unit.size && value%unit.size == 0 {
			return fmt.Sprintf("%d %s", value/unit.size, unit.name)
		}
	}
	return Bytes(value)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%s %ss", count(int64(n)), noun)
}

func verb(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
