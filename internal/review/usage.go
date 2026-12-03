package review

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// What a review spent. An adapter reports the tokens of a reviewer's turn in
// its prompt response, and some report what the session cost. The figures
// stay on this machine: they are in the check's report and in last.json, and
// are not part of what review tracking sends.

// Usage is what one reviewer's model calls used in this check, its retry
// included, as its adapter reported it.
type Usage struct {
	// Prompts is how many prompts the reviewer was sent; a retry is a second.
	Prompts int `json:"prompts"`
	// Unreported is how many of those ended without a token report, such as
	// a turn that timed out, so the counts below leave them out.
	Unreported int `json:"unreported,omitempty"`
	// InputTokens are the prompt tokens neither read from a cache nor
	// written to one.
	InputTokens       int64 `json:"inputTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
	// OutputTokens include the reasoning tokens.
	OutputTokens    int64 `json:"outputTokens"`
	ReasoningTokens int64 `json:"reasoningTokens,omitempty"`
	// ReportedUSD is the adapter's own figure for what its sessions cost.
	// Claude Code gives one, at its list prices even on a subscription, and
	// the OpenRouter reviewer adds up what OpenRouter charged.
	ReportedUSD *float64 `json:"reportedUsd,omitempty"`
	// RequestMultiplier is how many requests Copilot counts one prompt on
	// the reviewer's model as, for a plan that bills by the request.
	RequestMultiplier *float64 `json:"requestMultiplier,omitempty"`
	// Partial is set when the report covers less than the reviewer used:
	// OpenCode gives only a turn's last model call, and a retry can give a
	// cost for one attempt and none for the other.
	Partial bool `json:"partial,omitempty"`
}

// tokens reads an adapter's report. Adapters agree on the field names and
// not on what they count: Codex and Claude leave cached tokens out of
// inputTokens, dsh counts them in it, and reasoning is part of the output
// for some and beside it for others. totalTokens says which, since only one
// reading adds up to it; a report that fits none is taken as Codex's.
func tokens(u acp.Usage) Usage {
	value := func(p *int) int64 {
		if p == nil || *p < 0 {
			return 0
		}
		return int64(*p)
	}
	input, output := max(int64(u.InputTokens), 0), max(int64(u.OutputTokens), 0)
	read, write, thought := value(u.CachedReadTokens), value(u.CachedWriteTokens), value(u.ThoughtTokens)
	total := int64(u.TotalTokens)
	out := Usage{InputTokens: input, CachedReadTokens: read, CachedWriteTokens: write, OutputTokens: output, ReasoningTokens: thought}
	cachedInInput := input >= read+write
	switch total {
	case input + read + write + output:
	case input + read + write + output + thought:
		out.OutputTokens += thought
	case input + output:
		if cachedInInput {
			out.InputTokens -= read + write
		}
	case input + output + thought:
		out.OutputTokens += thought
		if cachedInInput {
			out.InputTokens -= read + write
		}
	}
	return out
}

// turnUsage is the usage of one prompt: the adapter's token report, when the
// turn ended with one, and the session's cost, when the adapter sent it.
func turnUsage(reported *acp.Usage, cost *acp.Cost, multiplier *float64) *Usage {
	u := Usage{Unreported: 1}
	if reported != nil {
		u = tokens(*reported)
	}
	u.Prompts = 1
	// A cost in another currency cannot be added to the rest.
	if cost != nil && strings.EqualFold(cost.Currency, "USD") && cost.Amount >= 0 && !math.IsInf(cost.Amount, 0) && !math.IsNaN(cost.Amount) {
		amount := cost.Amount
		u.ReportedUSD = &amount
	}
	u.RequestMultiplier = multiplier
	return &u
}

// plus adds a later attempt's usage to an earlier one's. Either may be nil,
// for an attempt that never sent a prompt.
func (u *Usage) plus(later *Usage) *Usage {
	if u == nil {
		return later
	}
	if later == nil {
		return u
	}
	sum := *later
	sum.Prompts += u.Prompts
	sum.Unreported += u.Unreported
	sum.InputTokens += u.InputTokens
	sum.CachedReadTokens += u.CachedReadTokens
	sum.CachedWriteTokens += u.CachedWriteTokens
	sum.OutputTokens += u.OutputTokens
	sum.ReasoningTokens += u.ReasoningTokens
	if u.ReportedUSD != nil {
		total := *u.ReportedUSD
		if later.ReportedUSD != nil {
			total += *later.ReportedUSD
		}
		sum.ReportedUSD = &total
	}
	// A cost from one attempt alone is not the cost of both.
	sum.Partial = u.Partial || later.Partial || (u.ReportedUSD == nil) != (later.ReportedUSD == nil)
	if sum.RequestMultiplier == nil {
		sum.RequestMultiplier = u.RequestMultiplier
	}
	return &sum
}

// copilotMultiplier reads the request multiplier Copilot lists for a model,
// such as "1x" or "0.33x".
func copilotMultiplier(o acp.SessionConfigSelectOption) *float64 {
	text, _ := o.Meta["copilotUsage"].(string)
	n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(text), "x"), 64)
	if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil
	}
	return &n
}

// Price is what a model costs, in US dollars.
type Price struct {
	// Input, CachedRead, CachedWrite and Output are per million tokens. A
	// cache price left out is the input price.
	Input       float64  `json:"input,omitempty"`
	CachedRead  *float64 `json:"cachedRead,omitempty"`
	CachedWrite *float64 `json:"cachedWrite,omitempty"`
	Output      float64  `json:"output,omitempty"`
	// Request is the price of one prompt, times the model's Copilot
	// multiplier when it has one, for a plan that bills by the request.
	Request float64 `json:"request,omitempty"`
}

// priceFields are the names a price is written with, in the order shown.
var priceFields = []string{"input", "cachedRead", "cachedWrite", "output", "request"}

// ParsePrice reads a price written as name=value pairs, such as
// "input=2,cachedRead=0.1,output=10" or "request=0.04".
func ParsePrice(text string) (Price, error) {
	var p Price
	seen := map[string]bool{}
	for _, pair := range strings.Split(text, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			return Price{}, fmt.Errorf("want name=value pairs of %s, such as input=2,output=10", strings.Join(priceFields, ", "))
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return Price{}, fmt.Errorf("%s=%s is not a price: want a number of US dollars, zero or more", name, value)
		}
		name = strings.TrimSpace(name)
		if seen[name] {
			return Price{}, fmt.Errorf("%s is set twice", name)
		}
		seen[name] = true
		switch name {
		case "input":
			p.Input = n
		case "cachedRead":
			p.CachedRead = &n
		case "cachedWrite":
			p.CachedWrite = &n
		case "output":
			p.Output = n
		case "request":
			p.Request = n
		default:
			return Price{}, fmt.Errorf("unknown price field %q: want %s", name, strings.Join(priceFields, ", "))
		}
	}
	return p, nil
}

// Check refuses a price read from a hand-edited config that is not a number
// of dollars.
func (p Price) Check() error {
	fields := map[string]float64{"input": p.Input, "output": p.Output, "request": p.Request}
	if p.CachedRead != nil {
		fields["cachedRead"] = *p.CachedRead
	}
	if p.CachedWrite != nil {
		fields["cachedWrite"] = *p.CachedWrite
	}
	for _, name := range priceFields {
		if n, ok := fields[name]; ok && (n < 0 || math.IsInf(n, 0) || math.IsNaN(n)) {
			return fmt.Errorf("%s is not a price: want a number of US dollars, zero or more", name)
		}
	}
	return nil
}

// String writes the price as ParsePrice reads it.
func (p Price) String() string {
	number := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	var parts []string
	if p.Input != 0 || p.Output != 0 || p.CachedRead != nil || p.CachedWrite != nil || p.Request == 0 {
		parts = append(parts, "input="+number(p.Input))
		if p.CachedRead != nil {
			parts = append(parts, "cachedRead="+number(*p.CachedRead))
		}
		if p.CachedWrite != nil {
			parts = append(parts, "cachedWrite="+number(*p.CachedWrite))
		}
		parts = append(parts, "output="+number(p.Output))
	}
	if p.Request != 0 {
		parts = append(parts, "request="+number(p.Request))
	}
	return strings.Join(parts, ",")
}

// usd is what the usage costs at this price.
func (p Price) usd(u Usage) float64 {
	read, write := p.Input, p.Input
	if p.CachedRead != nil {
		read = *p.CachedRead
	}
	if p.CachedWrite != nil {
		write = *p.CachedWrite
	}
	multiplier := 1.0
	if u.RequestMultiplier != nil {
		multiplier = *u.RequestMultiplier
	}
	perToken := float64(u.InputTokens)*p.Input + float64(u.CachedReadTokens)*read + float64(u.CachedWriteTokens)*write + float64(u.OutputTokens)*p.Output
	return perToken/1e6 + float64(u.Prompts)*multiplier*p.Request
}

// PriceTable names prices by model id, by family, or by adapter.
type PriceTable map[string]Price

// ListPricesDate is the day the list prices below were read.
const ListPricesDate = "2026-12-03"

// ListedPrice is the built-in price of one generation of a family's model.
type ListedPrice struct {
	Family Family
	// Version is the model's version as its id gives it, such as "5.5".
	// Empty for a family whose every model costs the same.
	Version string
	Price   Price
}

// Name is how a cost names the entry, such as "sonnet 5.5".
func (l ListedPrice) Name() string {
	if l.Version == "" {
		return string(l.Family)
	}
	return string(l.Family) + " " + l.Version
}

// listPrices are the providers' published API prices, per million tokens, as
// OpenRouter listed them on ListPricesDate, of each generation of a family a
// reviewer may run on: the newest first, which is the one the family's own
// adapter reviews on, then the older ones another adapter, such as Copilot,
// may still offer. Generations differ in price, so one's price is never used
// for another. A model on the user's own machine costs nothing. The opt-in
// hosted families are left out: which model they run, and so its price, is the
// user's choice or the CLI's of the day.
var listPrices = []ListedPrice{
	{Terra, "6.1", Price{Input: 1, CachedRead: dollars(0.05), CachedWrite: dollars(1.25), Output: 5}},
	{Terra, "5.6", Price{Input: 2, CachedRead: dollars(0.20), CachedWrite: dollars(2.50), Output: 12}},
	{Sol, "6.2", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
	{Sol, "6.1", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
	{Sol, "6", Price{Input: 2, CachedRead: dollars(0.20), CachedWrite: dollars(2.50), Output: 10}},
	{Sol, "5.6", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 30}},
	{Flash, "4.1", Price{Input: 0.02, CachedRead: dollars(0.001), Output: 0.20}},
	{Haiku, "5.5", Price{Input: 0.10, CachedRead: dollars(0.01), CachedWrite: dollars(0.125), Output: 0.50}},
	{Haiku, "4.5", Price{Input: 1, CachedRead: dollars(0.10), CachedWrite: dollars(1.25), Output: 5}},
	{Sonnet, "5.5", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
	{Sonnet, "5", Price{Input: 2, CachedRead: dollars(0.20), CachedWrite: dollars(2.50), Output: 10}},
	{Sonnet, "4.6", Price{Input: 3, CachedRead: dollars(0.30), CachedWrite: dollars(3.75), Output: 15}},
	{Sonnet, "4.5", Price{Input: 3, CachedRead: dollars(0.30), CachedWrite: dollars(3.75), Output: 15}},
	{Opus, "5.5", Price{Input: 4, CachedRead: dollars(0.20), CachedWrite: dollars(5), Output: 20}},
	{Opus, "5", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 25}},
	{Opus, "4.8", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 25}},
	{Opus, "4.7", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 25}},
	{Opus, "4.6", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 25}},
	{Opus, "4.5", Price{Input: 5, CachedRead: dollars(0.50), CachedWrite: dollars(6.25), Output: 25}},
	{Ollama, "", Price{}},
}

func dollars(n float64) *float64 { return &n }

// ListPrices is a copy of the built-in prices, a family's newest model first.
func ListPrices() []ListedPrice {
	return slices.Clone(listPrices)
}

// modelVersion is the version a model id names, as "major.minor" or "major":
// "claude-haiku-5-5-20251001" and "claude-haiku-5.5" are both "5.5". A run of
// four or more digits is a date or a build, not part of the version. Empty
// when the id names none, as an adapter's alias for its current model does.
func modelVersion(model string) string {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	var parts []string
	for _, n := range nums.FindAllString(model, -1) {
		if len(n) >= 4 || len(parts) == 2 {
			break
		}
		parts = append(parts, n)
	}
	return strings.Join(parts, ".")
}

// listPrice is the built-in price of the model a reviewer ran: its family's,
// for the version the model id names. An id that names no version is the
// adapter's name for the family's current model, priced as the newest listed.
// A version with no listed price has none: another generation's price would
// be a guess, and generations of one family have differed tenfold.
func listPrice(f Family, model string) (ListedPrice, bool) {
	version := modelVersion(model)
	for _, l := range listPrices {
		if l.Family == f && (version == "" || l.Version == "" || l.Version == version) {
			return l, true
		}
	}
	return ListedPrice{}, false
}

// Where a cost figure came from.
const (
	// CostConfigured: the tokens at a price the user set in review.prices.
	CostConfigured = "configured"
	// CostReported: the adapter's own figure.
	CostReported = "reported"
	// CostList: the tokens at the built-in list prices.
	CostList = "list"
)

// Cost is what a reviewer's usage comes to.
type Cost struct {
	USD float64 `json:"usd"`
	// Source is CostConfigured, CostReported or CostList.
	Source string `json:"source"`
	// Price names the price table entry the figure used, when it used one.
	Price string `json:"price,omitempty"`
	// Partial is set when the figure leaves usage out: a prompt ended
	// without a token report, or the usage is itself Partial.
	Partial bool `json:"partial,omitempty"`
}

// price works out what a reviewer's usage cost. A price the user set always
// applies, then the adapter's own figure, then the list price of the model it
// ran on. A reviewer on Copilot's Auto has none: Copilot picked its model.
func (r Reviewer) price(configured PriceTable) *Cost {
	u := r.Usage
	if u == nil {
		return nil
	}
	keys := []string{r.Model}
	if r.Model != copilotAuto {
		keys = append(keys, string(r.Family))
	}
	keys = append(keys, r.Adapter)
	for _, key := range keys {
		if key == "" {
			continue
		}
		if p, ok := configured[key]; ok {
			// Without a token report only a request price has anything to
			// count; the adapter's own figure, if it gave one, still stands.
			if u.Unreported == u.Prompts && p.Request == 0 {
				break
			}
			return &Cost{USD: p.usd(*u), Source: CostConfigured, Price: key, Partial: u.Unreported > 0 || u.Partial}
		}
	}
	if u.ReportedUSD != nil {
		return &Cost{USD: *u.ReportedUSD, Source: CostReported, Partial: u.Unreported > 0 || u.Partial}
	}
	if u.Unreported == u.Prompts || r.Model == copilotAuto {
		return nil
	}
	if l, ok := listPrice(r.Family, r.Model); ok {
		return &Cost{USD: l.Price.usd(*u), Source: CostList, Price: l.Name(), Partial: u.Unreported > 0 || u.Partial}
	}
	return nil
}

// Billing says how a reviewer's login pays for its usage.
const (
	// BillingMetered: each token is paid for.
	BillingMetered = "metered"
	// BillingSubscription: a plan with an allowance, so a list-price figure
	// is what the same usage would cost metered, not what was paid.
	BillingSubscription = "subscription"
	// BillingLocal: a model on the user's own machine.
	BillingLocal = "local"
)

// ParseBilling accepts the billing values a user may set.
func ParseBilling(value string) (string, error) {
	switch value {
	case BillingMetered, BillingSubscription, BillingLocal:
		return value, nil
	}
	return "", fmt.Errorf("want %s, %s or %s", BillingMetered, BillingSubscription, BillingLocal)
}

// BillingFor is how an adapter's login pays: what the user set, else what
// the adapter can only be. Claude Code, Codex, Grok and Antigravity take
// either a plan or an API key, so theirs is unknown until set.
func BillingFor(adapter string, configured map[string]string) string {
	if b := configured[adapter]; b != "" {
		return b
	}
	switch {
	case adapter == dshAdapter, adapter == kimiAdapter, IsChatAdapter(adapter):
		return BillingMetered
	case adapter == copilotAdapter:
		return BillingSubscription
	case adapter == ollamaAdapter:
		return BillingLocal
	}
	return ""
}

// BillingAdapters lists the adapter names review.billing accepts.
func BillingAdapters() []string {
	names := []string{codexAdapter, dshAdapter, "claude", copilotAdapter, antigravityAdapter, kimiAdapter, grokAdapter, ollamaAdapter, AdapterName(OpenRouter)}
	sort.Strings(names)
	return names
}

// settle prices each reviewer's usage and names how its login pays.
func settle(reviewers []Reviewer, s Settings) {
	for i := range reviewers {
		r := &reviewers[i]
		if r.Usage == nil {
			continue
		}
		r.Cost = r.price(s.Prices)
		r.Billing = BillingFor(r.Adapter, s.Billing)
	}
}

// withoutUsage is the reviewers of a reused review: it ran no model, so the
// earlier run's usage is not this check's.
func withoutUsage(reviewers []Reviewer) []Reviewer {
	out := make([]Reviewer, len(reviewers))
	for i, r := range reviewers {
		r.Usage, r.Cost, r.Billing = nil, nil, ""
		out[i] = r
	}
	return out
}

// CostSummary is what a review cost, over the reviewers with a figure.
type CostSummary struct {
	USD float64 `json:"usd"`
	// Priced is how many reviewers USD adds up. At zero there is no figure
	// at all, which is not a review that cost nothing.
	Priced int `json:"priced"`
	// Unpriced names the reviewers that were prompted and have no figure:
	// their adapter reported no cost and no price covers their model.
	Unpriced []string `json:"unpriced,omitempty"`
	// Partial is set when a figure leaves out a prompt that ended without a
	// token report.
	Partial bool `json:"partial,omitempty"`
}

// Cost adds up what the review's reviewers cost; nil when none was prompted,
// as in a reused review.
func (v Verdict) Cost() *CostSummary {
	var sum CostSummary
	prompted := false
	for _, r := range v.Reviewers {
		if r.Usage == nil {
			continue
		}
		prompted = true
		if r.Cost == nil {
			sum.Unpriced = append(sum.Unpriced, r.Name)
			continue
		}
		sum.USD += r.Cost.USD
		sum.Priced++
		sum.Partial = sum.Partial || r.Cost.Partial
	}
	if !prompted {
		return nil
	}
	return &sum
}
