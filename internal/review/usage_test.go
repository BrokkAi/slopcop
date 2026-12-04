package review

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

func intPtr(n int) *int { return &n }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// TestTokensReadsEachAdaptersCounting uses the token reports of real turns:
// the adapters name the fields alike and count them differently.
func TestTokensReadsEachAdaptersCounting(t *testing.T) {
	for name, tc := range map[string]struct {
		in   acp.Usage
		want Usage
	}{
		// claude-agent-acp 0.100.0: cached tokens beside the input.
		"claude": {acp.Usage{InputTokens: 4, OutputTokens: 2080, CachedReadTokens: intPtr(54442), CachedWriteTokens: intPtr(64274), TotalTokens: 120800},
			Usage{InputTokens: 4, CachedReadTokens: 54442, CachedWriteTokens: 64274, OutputTokens: 2080}},
		// codex-acp 2.5.0: the same, with reasoning inside the output.
		"codex": {acp.Usage{InputTokens: 130266, OutputTokens: 1013, CachedReadTokens: intPtr(378752), CachedWriteTokens: intPtr(0), ThoughtTokens: intPtr(230), TotalTokens: 510031},
			Usage{InputTokens: 130266, CachedReadTokens: 378752, OutputTokens: 1013, ReasoningTokens: 230}},
		// dsh-acp 0.6.0: cached tokens inside the input.
		"dsh": {acp.Usage{InputTokens: 840036, OutputTokens: 38186, CachedReadTokens: intPtr(802048), TotalTokens: 878222},
			Usage{InputTokens: 37988, CachedReadTokens: 802048, OutputTokens: 38186}},
		// Copilot CLI 1.0.114.
		"copilot": {acp.Usage{InputTokens: 4149, OutputTokens: 5, CachedReadTokens: intPtr(0), CachedWriteTokens: intPtr(0), ThoughtTokens: intPtr(0), TotalTokens: 4154},
			Usage{InputTokens: 4149, OutputTokens: 5}},
		"reasoning beside the output": {acp.Usage{InputTokens: 100, OutputTokens: 10, ThoughtTokens: intPtr(40), TotalTokens: 150},
			Usage{InputTokens: 100, OutputTokens: 50, ReasoningTokens: 40}},
		// A total that fits no reading leaves the fields as reported.
		"unknown": {acp.Usage{InputTokens: 100, OutputTokens: 10, CachedReadTokens: intPtr(500), TotalTokens: 7},
			Usage{InputTokens: 100, CachedReadTokens: 500, OutputTokens: 10}},
	} {
		if got := tokens(tc.in); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestTurnUsage(t *testing.T) {
	u := turnUsage(nil, nil, nil)
	if u.Prompts != 1 || u.Unreported != 1 || u.ReportedUSD != nil {
		t.Fatalf("%+v", u)
	}
	// A cost in another currency cannot be added to dollars.
	if u = turnUsage(&acp.Usage{InputTokens: 1, TotalTokens: 1}, &acp.Cost{Amount: 2, Currency: "EUR"}, nil); u.ReportedUSD != nil || u.Unreported != 0 {
		t.Fatalf("%+v", u)
	}
	if u = turnUsage(nil, &acp.Cost{Amount: 0.5, Currency: "usd"}, nil); u.ReportedUSD == nil || *u.ReportedUSD != 0.5 {
		t.Fatalf("%+v", u)
	}
}

func TestUsagePlus(t *testing.T) {
	half, two := 0.5, 2.0
	first := &Usage{Prompts: 1, Unreported: 1}
	second := &Usage{Prompts: 1, InputTokens: 10, OutputTokens: 5, ReportedUSD: &half, RequestMultiplier: &two}
	sum := first.plus(second)
	if sum.Prompts != 2 || sum.Unreported != 1 || sum.InputTokens != 10 || *sum.ReportedUSD != 0.5 || *sum.RequestMultiplier != 2 {
		t.Fatalf("%+v", sum)
	}
	if sum = second.plus(second); *sum.ReportedUSD != 1 || sum.OutputTokens != 10 || sum.Partial {
		t.Fatalf("%+v", sum)
	}
	sum = (&Usage{Prompts: 1, InputTokens: 10}).plus(second)
	// A cost from one attempt alone leaves the other's out.
	if !sum.Partial {
		t.Fatalf("%+v", sum)
	}
	if sum = first.plus(second); !sum.Partial {
		t.Fatalf("%+v", sum)
	}
	if sum = (&Usage{Prompts: 1, InputTokens: 1}).plus(&Usage{Prompts: 1, InputTokens: 1}); sum.Partial {
		t.Fatalf("%+v", sum)
	}
	var none *Usage
	if none.plus(second) != second || second.plus(nil) != second || none.plus(nil) != nil {
		t.Fatal("a missing attempt changed the sum")
	}
}

func TestCopilotMultiplier(t *testing.T) {
	for text, want := range map[string]float64{"1x": 1, "0.33x": 0.33, "0x": 0, " 3x ": 3} {
		got := copilotMultiplier(acp.SessionConfigSelectOption{Meta: map[string]any{"copilotUsage": text}})
		if got == nil || *got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	for _, meta := range []map[string]any{nil, {"copilotUsage": "free"}, {"copilotUsage": 1}, {"copilotUsage": "-1x"}} {
		if got := copilotMultiplier(acp.SessionConfigSelectOption{Meta: meta}); got != nil {
			t.Errorf("%v: %v", meta, *got)
		}
	}
}

func TestParsePrice(t *testing.T) {
	p, err := ParsePrice("input=2, cachedRead=0.1,output=10")
	if err != nil || p.Input != 2 || *p.CachedRead != 0.1 || p.CachedWrite != nil || p.Output != 10 {
		t.Fatalf("%+v %v", p, err)
	}
	if got := p.String(); got != "input=2,cachedRead=0.1,output=10" {
		t.Fatal(got)
	}
	if p, err = ParsePrice("request=0.04"); err != nil || p.String() != "request=0.04" {
		t.Fatalf("%+v %v", p, err)
	}
	// A free model is a price too.
	if p, err = ParsePrice("input=0,output=0"); err != nil || p.String() != "input=0,output=0" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"", "2", "input=two", "input=-1", "input=NaN", "input=Inf", "inputs=2", "input=1,input=2"} {
		if _, err := ParsePrice(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	nan := math.NaN()
	if (Price{CachedRead: &nan}).Check() == nil || (Price{Output: -1}).Check() == nil || (Price{Input: 1}).Check() != nil {
		t.Fatal("Check")
	}
}

func TestPriceUSD(t *testing.T) {
	// The cached prices fall back to the input price.
	u := Usage{Prompts: 2, InputTokens: 1_000_000, CachedReadTokens: 2_000_000, CachedWriteTokens: 1_000_000, OutputTokens: 500_000}
	if got := (Price{Input: 2, Output: 10}).usd(u); !near(got, 2+4+2+5) {
		t.Fatal(got)
	}
	tenth := 0.1
	if got := (Price{Input: 2, CachedRead: &tenth, Output: 10}).usd(u); !near(got, 2+0.2+2+5) {
		t.Fatal(got)
	}
	// A request price counts each prompt, times Copilot's multiplier.
	three := 3.0
	u.RequestMultiplier = &three
	if got := (Price{Request: 0.04}).usd(u); !near(got, 0.24) {
		t.Fatal(got)
	}
}

func TestReviewerPrice(t *testing.T) {
	fixedListPrices(t)
	reported := 0.5
	usage := &Usage{Prompts: 1, InputTokens: 1_000_000, OutputTokens: 100_000}
	sonnet := Reviewer{Name: "1-sonnet", Family: Sonnet, Adapter: "claude", Model: "claude-sonnet-5-5", Usage: usage}
	// No price of the user's: the list price of the family.
	if c := sonnet.price(nil); c == nil || c.Source != CostList || c.Price != "sonnet 5.5" || !near(c.USD, 2+1) {
		t.Fatalf("%+v", c)
	}
	// The adapter's own figure comes before the list price.
	withReport := sonnet
	withReport.Usage = &Usage{Prompts: 1, InputTokens: 1_000_000, ReportedUSD: &reported}
	if c := withReport.price(nil); c == nil || c.Source != CostReported || c.USD != 0.5 {
		t.Fatalf("%+v", c)
	}
	// The user's price comes before both, the model's before the family's
	// before the adapter's.
	table := PriceTable{"claude": {Input: 100}, "sonnet": {Input: 10}}
	if c := withReport.price(table); c == nil || c.Source != CostConfigured || c.Price != "sonnet" || !near(c.USD, 10) {
		t.Fatalf("%+v", c)
	}
	table["claude-sonnet-5-5"] = Price{Input: 1}
	if c := sonnet.price(table); c == nil || c.Price != "claude-sonnet-5-5" || !near(c.USD, 1) {
		t.Fatalf("%+v", c)
	}
	if c := sonnet.price(PriceTable{"claude": {Input: 100}}); c == nil || c.Price != "claude" {
		t.Fatalf("%+v", c)
	}
	// Copilot picked Auto's model, so the family's price is not its price.
	auto := Reviewer{Family: Haiku, Adapter: copilotAdapter, Model: copilotAuto, Usage: usage}
	if c := auto.price(PriceTable{"haiku": {Input: 1}}); c != nil {
		t.Fatalf("%+v", c)
	}
	if c := auto.price(PriceTable{"copilot": {Request: 0.04}}); c == nil || c.Price != "copilot" || !near(c.USD, 0.04) {
		t.Fatalf("%+v", c)
	}
	// A family with no list price, and a reviewer that reported nothing.
	if c := (Reviewer{Family: Kimi, Adapter: kimiAdapter, Model: "kimi-k3", Usage: usage}).price(nil); c != nil {
		t.Fatalf("%+v", c)
	}
	silent := sonnet
	silent.Usage = &Usage{Prompts: 1, Unreported: 1}
	if c := silent.price(table); c != nil {
		t.Fatalf("%+v", c)
	}
	// A retry whose first attempt reported nothing leaves the figure short.
	retried := sonnet
	retried.Usage = &Usage{Prompts: 2, Unreported: 1, InputTokens: 1_000_000}
	if c := retried.price(nil); c == nil || !c.Partial {
		t.Fatalf("%+v", c)
	}
	if c := (Reviewer{Family: Ollama, Adapter: ollamaAdapter, Model: "ollama/qwen", Usage: usage}).price(nil); c == nil || c.USD != 0 {
		t.Fatalf("%+v", c)
	}
	// A token price has nothing to count when no prompt reported tokens, as
	// on a timeout: the adapter's own figure stands, and without one there is
	// no figure. A request price still counts the prompts.
	timedOut := sonnet
	timedOut.Usage = &Usage{Prompts: 1, Unreported: 1, ReportedUSD: &reported}
	if c := timedOut.price(PriceTable{"sonnet": {Input: 1, Output: 1}}); c == nil || c.Source != CostReported || c.USD != reported || !c.Partial {
		t.Fatalf("%+v", c)
	}
	timedOut.Usage = &Usage{Prompts: 1, Unreported: 1}
	if c := timedOut.price(PriceTable{"sonnet": {Input: 1, Output: 1}}); c != nil {
		t.Fatalf("%+v", c)
	}
	if c := timedOut.price(PriceTable{"sonnet": {Request: 0.5}}); c == nil || c.Source != CostConfigured || !near(c.USD, 0.5) {
		t.Fatalf("%+v", c)
	}
	// A report that covers part of the usage makes a part of the cost.
	short := sonnet
	short.Usage = &Usage{Prompts: 2, InputTokens: 10, ReportedUSD: &reported, Partial: true}
	if c := short.price(nil); c == nil || c.Source != CostReported || !c.Partial {
		t.Fatalf("%+v", c)
	}
}

func TestBillingFor(t *testing.T) {
	for adapter, want := range map[string]string{"codex": "", "claude": "", dshAdapter: BillingMetered, copilotAdapter: BillingSubscription, ollamaAdapter: BillingLocal, "openrouter": BillingMetered} {
		if got := BillingFor(adapter, nil); got != want {
			t.Errorf("%s: %q, want %q", adapter, got, want)
		}
	}
	if got := BillingFor("claude", map[string]string{"claude": BillingSubscription}); got != BillingSubscription {
		t.Fatal(got)
	}
}

// TestReviewRecordsUsageAndCost runs reviewers that report their usage: the
// tokens and the cost reach the verdict, and a reused review has none.
func TestReviewRecordsUsageAndCost(t *testing.T) {
	fixedListPrices(t)
	root, c, store := reviewRepo(t)
	o := Options{Root: root, Intent: "request", Settings: Settings{
		Reviewers: []Family{Terra, Haiku},
		Adapters: map[string][]string{
			// Codex reports tokens alone, Claude Code its cost too.
			"codex":  append(fakeAdapter("clean", "gpt-6.1-terra", ""), "--fake-usage=1000000,4000000,0,200000,5000,5200000"),
			"claude": append(fakeAdapter("clean", "haiku", ""), "--fake-usage=4,300,50,20,0,374,0.25"),
		},
		Billing: map[string]string{"claude": BillingSubscription},
	}}
	v := Run(context.Background(), store, c, o)
	if v.Status != StatusClean || len(v.Reviewers) != 2 {
		t.Fatalf("%+v", v)
	}
	terra, haiku := v.Reviewers[0], v.Reviewers[1]
	if u := terra.Usage; u == nil || *u != (Usage{Prompts: 1, InputTokens: 1000000, CachedReadTokens: 4000000, OutputTokens: 200000, ReasoningTokens: 5000}) {
		t.Fatalf("%+v", u)
	}
	// 1M input at $1, 4M cached at $0.05 and 0.2M output at $5.
	if terra.Cost == nil || terra.Cost.Source != CostList || !near(terra.Cost.USD, 1+0.2+1) || terra.Billing != "" {
		t.Fatalf("%+v %q", terra.Cost, terra.Billing)
	}
	if u := haiku.Usage; u == nil || u.ReportedUSD == nil || *u.ReportedUSD != 0.25 || u.CachedWriteTokens != 50 {
		t.Fatalf("%+v", u)
	}
	if haiku.Cost == nil || haiku.Cost.Source != CostReported || haiku.Cost.USD != 0.25 || haiku.Billing != BillingSubscription {
		t.Fatalf("%+v %q", haiku.Cost, haiku.Billing)
	}
	if sum := v.Cost(); sum == nil || !near(sum.USD, 2.45) || len(sum.Unpriced) != 0 || sum.Partial {
		t.Fatalf("%+v", sum)
	}
	data, err := json.Marshal(terra)
	if err != nil || !strings.Contains(string(data), `"usage":{"prompts":1,"inputTokens":1000000,"cachedReadTokens":4000000,"cachedWriteTokens":0,"outputTokens":200000,"reasoningTokens":5000}`) || !strings.Contains(string(data), `"cost":{"usd":2.2,"source":"list","price":"terra 6.1"}`) {
		t.Fatalf("%s %v", data, err)
	}
	// The same check again runs no model, so it spent nothing.
	again := Run(context.Background(), store, c, o)
	if !again.Reused || again.Cost() != nil {
		t.Fatalf("%+v", again)
	}
	for _, r := range again.Reviewers {
		if r.Usage != nil || r.Cost != nil || r.Billing != "" {
			t.Fatalf("%+v", r)
		}
	}
}

// TestRetryUsageIsAdded checks that a reviewer's failed first attempt counts:
// its prompt was sent and paid for.
func TestRetryUsageIsAdded(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1,
		Adapters: map[string][]string{"codex": append(fakeAdapter("escalate", "gpt-6.1-terra", trace), "--fake-usage=100,0,0,10,0,110")},
		Prices:   PriceTable{"gpt-6.1-terra": {Input: 1, Output: 1}}}}
	v := Run(context.Background(), s, c, o)
	if v.Status != StatusClean || len(v.Reviewers) != 1 || v.Reviewers[0].FirstError == "" {
		t.Fatalf("%+v", v)
	}
	r := v.Reviewers[0]
	if u := r.Usage; u == nil || u.Prompts != 2 || u.Unreported != 0 || u.InputTokens != 200 || u.OutputTokens != 20 {
		t.Fatalf("%+v", u)
	}
	if r.Cost == nil || r.Cost.Source != CostConfigured || r.Cost.Price != "gpt-6.1-terra" || !near(r.Cost.USD, 220.0/1e6) {
		t.Fatalf("%+v", r.Cost)
	}
}

// TestUnpricedReviewerIsNamed checks that a reviewer with usage and no price
// is named rather than counted as free.
func TestUnpricedReviewerIsNamed(t *testing.T) {
	v := Verdict{Reviewers: []Reviewer{
		{Name: "1-kimi", Usage: &Usage{Prompts: 1, InputTokens: 5}},
		{Name: "2-terra", Usage: &Usage{Prompts: 1}, Cost: &Cost{USD: 1, Partial: true}},
		{Name: "3-sol"},
	}}
	sum := v.Cost()
	if sum == nil || sum.USD != 1 || sum.Priced != 1 || !sum.Partial || len(sum.Unpriced) != 1 || sum.Unpriced[0] != "1-kimi" {
		t.Fatalf("%+v", sum)
	}
	// With no figure at all the sum covers no reviewer.
	if sum = (Verdict{Reviewers: v.Reviewers[:1]}).Cost(); sum == nil || sum.Priced != 0 || len(sum.Unpriced) != 1 {
		t.Fatalf("%+v", sum)
	}
}

// TestUnknownBillingIsNamedOncePerAdapter checks that the adapters whose login
// may be a plan or an API key, with no review.billing set, are named once
// each, and that one whose billing is known or set is not.
func TestUnknownBillingIsNamedOncePerAdapter(t *testing.T) {
	v := Verdict{Reviewers: []Reviewer{
		{Name: "1-sonnet", Adapter: "claude", Usage: &Usage{Prompts: 1}},
		{Name: "2-terra", Adapter: codexAdapter, Usage: &Usage{Prompts: 1}},
		{Name: "3-opus", Adapter: "claude", Usage: &Usage{Prompts: 1}},
		{Name: "4-flash", Adapter: dshAdapter, Billing: BillingMetered, Usage: &Usage{Prompts: 1}},
		{Name: "5-grok", Adapter: grokAdapter},
	}}
	sum := v.Cost()
	if sum == nil || !slices.Equal(sum.BillingUnknown, []string{"claude", codexAdapter}) {
		t.Fatalf("%+v", sum)
	}
	settle(v.Reviewers, Settings{Billing: map[string]string{"claude": BillingSubscription}})
	if sum = v.Cost(); !slices.Equal(sum.BillingUnknown, []string{codexAdapter}) {
		t.Fatalf("%+v", sum)
	}
}

// TestCopilotReviewerRecordsItsMultiplier runs a Copilot reviewer on a model
// Copilot counts as three requests: the multiplier is kept with the usage, so
// a request price counts it.
func TestCopilotReviewerRecordsItsMultiplier(t *testing.T) {
	root, c, store := reviewRepo(t)
	settings := copilotSettings(append(copilotFake("copilot", "claude-sonnet-5.5@3x", ""), "--fake-usage=4149,0,0,5,0,4154"))
	settings.Reviewers, settings.MinCompleted = []Family{Sonnet}, 1
	settings.Prices = PriceTable{"copilot": {Request: 0.04}}
	v := Run(context.Background(), store, c, Options{Root: root, Intent: "request", Settings: settings})
	if v.Status != StatusClean || len(v.Reviewers) != 1 {
		t.Fatalf("%+v", v)
	}
	r := v.Reviewers[0]
	if u := r.Usage; u == nil || u.RequestMultiplier == nil || *u.RequestMultiplier != 3 || u.InputTokens != 4149 {
		t.Fatalf("%+v", u)
	}
	if r.Cost == nil || r.Cost.Price != "copilot" || !near(r.Cost.USD, 0.12) || r.Billing != BillingSubscription {
		t.Fatalf("%+v %q", r.Cost, r.Billing)
	}
	// Without a price of the user's, Copilot's tokens cost what the model
	// lists: Copilot bills its credits by the token.
	settings.Prices = nil
	settings.Reviewers = []Family{Sonnet}
	root, c, store = reviewRepo(t)
	v = Run(context.Background(), store, c, Options{Root: root, Intent: "request", Settings: settings})
	if r = v.Reviewers[0]; r.Cost == nil || r.Cost.Source != CostList || !strings.HasPrefix(r.Cost.Price, "sonnet ") {
		t.Fatalf("%+v", r)
	}
}

// TestRetryThatCannotStartKeepsWhatRan covers a reviewer whose first attempt
// used tokens and whose retry never started: the usage is still priced as the
// adapter and model that ran, not as the family alone.
func TestRetryThatCannotStartKeepsWhatRan(t *testing.T) {
	root, c, s := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	// The first start answers; the adapter then refuses to start again.
	adapter := append(fakeAdapter("fail-second-start", "gpt-6.1-terra", trace), "--fake-usage=100,0,0,10,0,110")
	o := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra}, MinCompleted: 1,
		Adapters: map[string][]string{"codex": adapter},
		Prices:   PriceTable{"codex": {Request: 0.5}},
		Billing:  map[string]string{"codex": BillingSubscription}}}
	v := Run(context.Background(), s, c, o)
	if len(v.Reviewers) != 1 || v.Reviewers[0].Status != StatusFailed || v.Reviewers[0].FirstError == "" {
		t.Fatalf("%+v", v)
	}
	r := v.Reviewers[0]
	if r.Usage == nil || r.Usage.Prompts != 1 || r.Adapter != "codex" || r.Model != "gpt-6.1-terra" {
		t.Fatalf("%+v", r)
	}
	if r.Cost == nil || r.Cost.Price != "codex" || !near(r.Cost.USD, 0.5) || r.Billing != BillingSubscription {
		t.Fatalf("%+v %q", r.Cost, r.Billing)
	}
}

// TestListPriceIsOfTheModelThatRan covers a reviewer on another generation of
// its family than the newest, as Copilot may offer: it is priced as that
// generation, and one with no listed price has no figure rather than another
// generation's.
func TestListPriceIsOfTheModelThatRan(t *testing.T) {
	fixedListPrices(t)
	for model, want := range map[string]string{
		"gpt-6.1-terra":              "6.1",
		"gpt-6.10-terra":             "6.10",
		"gpt-6-sol":                  "6",
		"claude-haiku-5-5":           "5.5",
		"claude-haiku-5-5-20251001":  "5.5",
		"claude-sonnet-5-20260101":   "5",
		"claude-opus-4-7-thinking":   "4.7",
		"anthropic/claude-haiku-4.5": "4.5",
		"deepseek-v4.1-flash-1017":   "4.1",
		"deepseek-flash":             "",
		"sonnet":                     "",
	} {
		if got := modelVersion(model); got != want {
			t.Errorf("%s: %q, want %q", model, got, want)
		}
	}
	usage := &Usage{Prompts: 1, InputTokens: 1_000_000, OutputTokens: 100_000}
	for _, tc := range []struct {
		family  Family
		model   string
		version string
		price   string
		usd     float64
	}{
		// An alias is priced as the version it stood for when it ran, and
		// an id that names its own version is priced as that one.
		{Sonnet, "sonnet", "4.6", "sonnet 4.6", 3 + 1.5},
		{Sonnet, "claude-sonnet-5", "4.6", "sonnet 5", 2 + 1},
		{Sonnet, "sonnet", "6", "", 0},
		{Haiku, "claude-haiku-5-5", "", "haiku 5.5", 0.10 + 0.05},
		{Haiku, "claude-haiku-4.5", "", "haiku 4.5", 1 + 0.5},
		{Sonnet, "claude-sonnet-4-6", "", "sonnet 4.6", 3 + 1.5},
		{Sol, "gpt-6.2-sol", "", "sol 6.2", 2 + 1},
		// An id with no version is the adapter's current model.
		{Flash, "deepseek-flash", "", "flash 4.1", 0.02 + 0.02},
		{Sonnet, "sonnet", "", "sonnet 5.5", 2 + 1},
		{Ollama, "ollama/qwen3:8b", "", "ollama", 0},
		// No listed price for this generation: no figure.
		{Haiku, "claude-haiku-6", "", "", 0},
		{Terra, "gpt-6.10-terra", "", "", 0},
		{Kimi, "kimi-k3", "", "", 0},
	} {
		c := (Reviewer{Family: tc.family, Model: tc.model, ModelVersion: tc.version, Usage: usage}).price(nil)
		if tc.price == "" {
			if c != nil {
				t.Errorf("%s: %+v, want no figure", tc.model, c)
			}
			continue
		}
		if c == nil || c.Source != CostList || c.Price != tc.price || !near(c.USD, tc.usd) {
			t.Errorf("%s: %+v, want %s %v", tc.model, c, tc.price, tc.usd)
		}
	}
	// A price set for the family applies to every generation of it.
	c := (Reviewer{Family: Haiku, Model: "claude-haiku-6", Usage: usage}).price(PriceTable{"haiku": {Input: 1}})
	if c == nil || c.Source != CostConfigured || !near(c.USD, 1) {
		t.Fatalf("%+v", c)
	}
}

// fixedListPrices swaps the built-in prices for a table that stays as it is.
// The daily sync changes the real one, so a test of how a price is found and
// applied names these prices instead.
func fixedListPrices(t *testing.T) {
	t.Helper()
	live := listPrices
	t.Cleanup(func() { listPrices = live })
	listPrices = []ListedPrice{
		{Terra, "6.1", "", Price{Input: 1, CachedRead: dollars(0.05), CachedWrite: dollars(1.25), Output: 5}},
		{Terra, "5.6", "", Price{Input: 2, CachedRead: dollars(0.20), CachedWrite: dollars(2.50), Output: 12}},
		{Sol, "6.2", "", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
		{Sol, "6.1", "", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
		{Flash, "4.1", "", Price{Input: 0.02, CachedRead: dollars(0.001), Output: 0.20}},
		{Haiku, "5.5", "", Price{Input: 0.10, CachedRead: dollars(0.01), CachedWrite: dollars(0.125), Output: 0.50}},
		{Haiku, "4.5", "", Price{Input: 1, CachedRead: dollars(0.10), CachedWrite: dollars(1.25), Output: 5}},
		{Sonnet, "5.5", "", Price{Input: 2, CachedRead: dollars(0.10), CachedWrite: dollars(2.50), Output: 10}},
		{Sonnet, "5", "", Price{Input: 2, CachedRead: dollars(0.20), CachedWrite: dollars(2.50), Output: 10}},
		{Sonnet, "4.6", "", Price{Input: 3, CachedRead: dollars(0.30), CachedWrite: dollars(3.75), Output: 15}},
		{Opus, "5.5", "", Price{Input: 4, CachedRead: dollars(0.20), CachedWrite: dollars(5), Output: 20}},
		{Ollama, "", "", Price{}},
	}
}

// TestListPrices holds the generated table to what a cost relies on. The
// prices themselves are the daily sync's to change, so no test names one.
func TestListPrices(t *testing.T) {
	if _, err := time.Parse(time.DateOnly, ListPricesDate); err != nil {
		t.Fatalf("ListPricesDate %q is not a day", ListPricesDate)
	}
	newest := map[Family]string{}
	seen := map[string]bool{}
	for _, l := range listPrices {
		if seen[l.Name()] {
			t.Errorf("%s is listed twice", l.Name())
		}
		seen[l.Name()] = true
		if l.Family == Ollama {
			if l.Version != "" || l.Price.String() != (Price{}).String() {
				t.Errorf("a local model is not free: %+v", l)
			}
			continue
		}
		// The service prices a stored review of an alias as the newest
		// generation listed by the review's day.
		if _, err := time.Parse(time.DateOnly, l.Since); err != nil {
			t.Errorf("%s: listed since %q, not a day", l.Name(), l.Since)
		}
		p := l.Price
		if p.Check() != nil || p.Input <= 0 || p.Output <= 0 || p.Request != 0 {
			t.Errorf("%s: %+v", l.Name(), p)
		}
		for _, cached := range []*float64{p.CachedRead, p.CachedWrite} {
			if cached != nil && *cached <= 0 {
				t.Errorf("%s: a cache price of %v", l.Name(), *cached)
			}
		}
		// A reviewer finds the entry by the version in its model id, so the
		// version is one modelVersion can give.
		if l.Version == "" || modelVersion("model-"+l.Version) != l.Version {
			t.Errorf("%s: no model id names version %q", l.Name(), l.Version)
		}
		// A family's first entry prices a model id that names no version, so
		// it is the newest.
		if first, ok := newest[l.Family]; !ok {
			newest[l.Family] = l.Version
		} else if compareVersions(l.Version, first) >= 0 {
			t.Errorf("%s is listed after %s %s", l.Name(), l.Family, first)
		}
	}
	for _, f := range Families {
		if _, ok := newest[f]; !ok {
			t.Errorf("%s has no list price", f)
		}
	}
	// The Kimi reviewer runs one model, and its price is found by that id.
	if l, ok := listPrice(Kimi, modelVersion(kimiModel)); !ok || l.Version != modelVersion(kimiModel) {
		t.Errorf("%s has no list price: %+v", kimiModel, l)
	}
	// The reviewers of these choose among models at different prices.
	for _, f := range []Family{Gemini, Grok, OpenRouter} {
		if _, ok := newest[f]; ok {
			t.Errorf("%s has a list price", f)
		}
	}
	// A caller cannot change the table.
	ListPrices()[0] = ListedPrice{}
	if listPrices[0].Family == "" {
		t.Error("ListPrices returned the table itself")
	}
}
