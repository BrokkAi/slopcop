package review

// What internal/listprices, which writes the built-in prices, needs to know
// about how a reviewer names and picks its model, so the price it reads for a
// model is found again by the reviewer that ran it.

// ModelVersion is the version a model id names, as listPrice matches it to a
// listed price: "5.5" for claude-haiku-5.5, and empty when the id names none.
func ModelVersion(model string) string { return modelVersion(model) }

// PinnedModel is the one model a family reviews on, for a family whose
// adapter does not choose among the models of a login.
func PinnedModel(f Family) (string, bool) {
	if f == Kimi {
		return kimiModel, true
	}
	return "", false
}
