package report

import (
	"fmt"
	"sort"
	"strings"
)

// inconclusiveReason is one of the analyzer's reason codes for leaving
// checks inconclusive, what it means in plain words, and how many of the
// named inconclusive checks gave it (BrokkAi/slopcop#141).
type inconclusiveReason struct {
	Reason string `json:"reason"`
	// Meaning is empty for a code the CLI does not know.
	Meaning string `json:"meaning,omitempty"`
	Checks  int    `json:"checks"`
}

// reasonCodes reads the analyzer's reason codes from a check's detail, such
// as `type=inconclusive reasons=partial_discovery,capability_incomplete`, in
// the order given and without repeats. It is nil when the detail names none.
func reasonCodes(detail string) []string {
	var codes []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(detail) {
		list, ok := strings.CutPrefix(field, "reasons=")
		if !ok {
			continue
		}
		for _, code := range strings.Split(list, ",") {
			if code != "" && !seen[code] {
				seen[code] = true
				codes = append(codes, code)
			}
		}
	}
	return codes
}

// reasonMeanings says in plain words what the analyzer's common reason codes
// mean for a check. A code missing here is shown as it came.
var reasonMeanings = map[string]string{
	"partial_discovery":          "the analysis could not find all the code the check needs to follow, such as a call it could not resolve, so some paths went unchecked",
	"capability_incomplete":      "the check needs analysis the analyzer does not yet support for this language or code construct",
	"reference_candidate_budget": "the check reached its limit on how many references it follows and stopped before following them all",
	"deadline_exceeded":          "the check ran out of time",
	"cancelled":                  "the check was stopped before it finished",
	"declared_inconclusive":      "the rule's author made it stop without a verdict in this case",
	"no_analyzable_files":        "no file in the check's scope could be analyzed",
}

// reasonMeaning is what a reason code means in plain words, or empty for a
// code the CLI does not know. Any other limit or budget code means the check
// stopped at a size limit.
func reasonMeaning(code string) string {
	if meaning, ok := reasonMeanings[code]; ok {
		return meaning
	}
	if strings.HasSuffix(code, "_budget") || strings.HasSuffix(code, "_limit") {
		return "the check reached an analysis size limit and stopped early"
	}
	return ""
}

// inconclusiveReasons groups the named inconclusive checks by reason code,
// most common first. A check with several codes counts under each.
func inconclusiveReasons(checks []inconclusiveCheck) []inconclusiveReason {
	counts := map[string]int{}
	for _, check := range checks {
		for _, code := range check.Reasons {
			counts[code]++
		}
	}
	reasons := make([]inconclusiveReason, 0, len(counts))
	for code, count := range counts {
		reasons = append(reasons, inconclusiveReason{Reason: code, Meaning: reasonMeaning(code), Checks: count})
	}
	sort.Slice(reasons, func(i, j int) bool {
		if reasons[i].Checks != reasons[j].Checks {
			return reasons[i].Checks > reasons[j].Checks
		}
		return reasons[i].Reason < reasons[j].Reason
	})
	return reasons
}

// writeInconclusiveReasons explains each reason code once, for the verbose
// human report, such as `  partial_discovery (3 checks): the analysis ...`.
func writeInconclusiveReasons(out *strings.Builder, checks []inconclusiveCheck) {
	reasons := inconclusiveReasons(checks)
	if len(reasons) == 0 {
		return
	}
	out.WriteString("Why they are inconclusive\n")
	for _, reason := range reasons {
		meaning := ""
		if reason.Meaning != "" {
			meaning = ": " + reason.Meaning
		}
		fmt.Fprintf(out, "  %s (%d of the named checks)%s\n", printable(reason.Reason), reason.Checks, meaning)
	}
}

// inconclusiveAdvice says what a clean result is worth when some
// inconclusive checks may concern the change, and what to do about it.
const inconclusiveAdvice = "A clean result does not show that these inconclusive checks found nothing in the change. " +
	"They need no fix or rerun; where it matters, read the changed code yourself for what they look for."
