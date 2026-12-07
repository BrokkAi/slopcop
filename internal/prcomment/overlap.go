package prcomment

import (
	"net/url"
	"strings"

	"github.com/BrokkAi/slopcop/internal/report"
)

// Overlap is the job summary's note that the SlopCop GitHub App also started
// a static check of the pull request head the report's check named, with a
// link to the App's check when the service gave one, or "" without one. It
// goes to the job summary only: the pull request's comments, the outcome and
// the exit code stay what they were.
func Overlap(r Report) string {
	o := r.PullRequestOverlap
	if o == nil || strings.TrimSpace(o.Message) == "" {
		return ""
	}
	note := "> [!NOTE]\n> " + quote(oneLine(o.Message))
	if link := pageLink(o.AppCheckURL); link != "" {
		note += " [View the App's check](" + link + ")."
	}
	return note + "\n"
}

// OverlapLine is Overlap for a terminal: the message and the link, on one
// line, or "".
func OverlapLine(r Report) string {
	o := r.PullRequestOverlap
	if o == nil || strings.TrimSpace(o.Message) == "" {
		return ""
	}
	line := report.Printable(oneLine(o.Message))
	if link := pageLink(o.AppCheckURL); link != "" {
		line += " " + link
	}
	return line
}

// pageLink is an https URL fit to put in a markdown link, or "".
func pageLink(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	return strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "<", "%3C", ">", "%3E").Replace(parsed.String())
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
