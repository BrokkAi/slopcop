package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/review"
)

// recorded serves testdata, a sample of the source's responses of
// 2026-12-03 cut down to the models and hosts the tests read.
func recorded(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var endpoints map[string]json.RawMessage
	if err := json.Unmarshal(raw, &endpoints); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join("testdata", "models.json"))
	})
	mux.HandleFunc("GET /models/{vendor}/{model}/endpoints", func(w http.ResponseWriter, r *http.Request) {
		body, ok := endpoints[r.PathValue("vendor")+"/"+r.PathValue("model")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func usd(n float64) *float64 { return &n }

func listed(f review.Family, version string, p review.Price) review.ListedPrice {
	return review.ListedPrice{Family: f, Version: version, Price: p}
}

// on dates an entry with the day the source first listed its generation.
func on(day string, l review.ListedPrice) review.ListedPrice {
	l.Since = day
	return l
}

// sample is the table the recorded responses give, with the model each price
// was read from.
var sample = []row{
	{on("2026-10-26", listed(review.Terra, "6.1", review.Price{Input: 1, CachedRead: usd(0.05), CachedWrite: usd(1.25), Output: 5})), "gpt-6.1-terra"},
	{on("2026-07-09", listed(review.Terra, "5.6", review.Price{Input: 2, CachedRead: usd(0.2), CachedWrite: usd(2.5), Output: 12})), "gpt-5.6-terra"},
	{on("2026-11-17", listed(review.Sol, "6.2", review.Price{Input: 2, CachedRead: usd(0.1), CachedWrite: usd(2.5), Output: 10})), "gpt-6.2-sol"},
	{on("2026-09-29", listed(review.Sol, "6.1", review.Price{Input: 2, CachedRead: usd(0.1), CachedWrite: usd(2.5), Output: 10})), "gpt-6.1-sol"},
	{on("2026-07-09", listed(review.Sol, "5.6", review.Price{Input: 5, CachedRead: usd(0.5), CachedWrite: usd(6.25), Output: 30})), "gpt-5.6-sol"},
	// DeepSeek sells the dated release of 4.1 alone; only other hosts serve
	// its 4, which is no list price.
	{on("2026-09-10", listed(review.Flash, "4.1", review.Price{Input: 0.3, CachedRead: usd(0.006), Output: 1.2})), "deepseek-v4.1-flash-1017"},
	{on("2026-10-07", listed(review.Haiku, "5.5", review.Price{Input: 0.1, CachedRead: usd(0.01), CachedWrite: usd(0.125), Output: 0.5})), "claude-haiku-5.5"},
	{on("2025-10-15", listed(review.Haiku, "4.5", review.Price{Input: 1, CachedRead: usd(0.1), CachedWrite: usd(1.25), Output: 5})), "claude-haiku-4.5"},
	{on("2026-09-28", listed(review.Sonnet, "5.5", review.Price{Input: 2, CachedRead: usd(0.1), CachedWrite: usd(2.5), Output: 10})), "claude-sonnet-5.5"},
	{on("2026-09-22", listed(review.Opus, "5.5", review.Price{Input: 4, CachedRead: usd(0.2), CachedWrite: usd(5), Output: 20})), "claude-opus-5.5"},
	{on("2025-11-24", listed(review.Opus, "4.5", review.Price{Input: 5, CachedRead: usd(0.5), CachedWrite: usd(6.25), Output: 25})), "claude-opus-4.5"},
	{on("2026-07-16", listed(review.Kimi, "3", review.Price{Input: 3, CachedRead: usd(0.3), Output: 15})), "kimi-k3"},
	{ListedPrice: listed(review.Ollama, "", review.Price{})},
}

// tableOf is the table rows make.
func tableOf(rows []row) []review.ListedPrice {
	var out []review.ListedPrice
	for _, r := range rows {
		out = append(out, r.ListedPrice)
	}
	return out
}

func sameRows(t *testing.T, got, want []row) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d rows, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if g := got[i]; g.Name() != w.Name() || g.model != w.model || g.Price.String() != w.Price.String() || g.Since != w.Since {
			t.Errorf("row %d: %s %s since %q from %q, want %s %s since %q from %q", i, g.Name(), g.Price, g.Since, g.model, w.Name(), w.Price, w.Since, w.model)
		}
	}
}

// TestReadRecordedSample reads the whole table from the recorded responses.
// Flash is the case the vendor's endpoint matters for: the model list's own
// price for it is a cheaper host's, input=0.02 and output=0.2.
func TestReadRecordedSample(t *testing.T) {
	s := source{recorded(t), http.DefaultClient}
	rows, err := read(context.Background(), s, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	sameRows(t, rows, sample)

	// Against the hand-typed table this replaced, Flash moved by more than
	// the bound, which stops the run until a person accepts it.
	typed := []review.ListedPrice{
		listed(review.Flash, "4.1", review.Price{Input: 0.02, CachedRead: usd(0.001), Output: 0.2}),
		listed(review.Sonnet, "5.5", review.Price{Input: 2, Output: 10}),
	}
	_, err = read(context.Background(), s, typed, nil, "")
	if err == nil || !strings.Contains(err.Error(), "flash 4.1: the input price went from 0.02 to 0.3") || !strings.Contains(err.Error(), "-accept flash") || strings.Contains(err.Error(), "sonnet") {
		t.Fatalf("%v", err)
	}
	if rows, err = read(context.Background(), s, typed, []string{"flash"}, ""); err != nil {
		t.Fatal(err)
	}
	sameRows(t, rows, sample)

	// Anthropic has retired Sonnet 4.5, and the sample has one other host
	// of it left. A table that never had the generation does not get it
	// (above); one that had it keeps the price it had, not that host's.
	retired := on("2025-09-29", listed(review.Sonnet, "4.5", review.Price{Input: 3.5, CachedRead: usd(0.3), Output: 15}))
	rows, err = read(context.Background(), s, []review.ListedPrice{retired}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// A generation keeps the first day the table had for it, which the
	// source can lose with the model that gave it.
	first := on("2026-08-01", listed(review.Flash, "4.1", review.Price{Input: 0.3, CachedRead: usd(0.006), Output: 1.2}))
	dated, err := read(context.Background(), s, []review.ListedPrice{first}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(dated, func(r row) bool { return r.Name() == "flash 4.1" }); i < 0 || dated[i].Since != "2026-08-01" {
		t.Fatalf("flash 4.1 lost its first day: %+v", dated)
	}
	at := slices.IndexFunc(rows, func(r row) bool { return r.Family == review.Sonnet && r.Version == "4.5" })
	if at < 1 || rows[at-1].Name() != "sonnet 5.5" || rows[at].Price.String() != retired.Price.String() {
		t.Fatalf("the retired generation did not keep its last price after the newer one: %v", rows)
	}
	if changed := changes(rows, []review.ListedPrice{retired}); strings.Contains(changed, "sonnet 4.5") {
		t.Fatalf("a kept price was reported as a change:\n%s", changed)
	}

	// The accepted run's table waits in a pull request. A later run has no
	// acceptance, and must not refuse the price that pull request holds; a
	// price that moved again is held to the bound as before.
	file, err := render("2026-12-03", tableOf(sample))
	if err != nil {
		t.Fatal(err)
	}
	if rows, err = read(context.Background(), s, typed, nil, proposal(file)); err != nil {
		t.Fatalf("a price an open proposal holds was refused: %v", err)
	}
	sameRows(t, rows, sample)
	// The day a generation was first listed is no price: a proposal that
	// gives another day, or none, as one from before the days did, still
	// holds the accepted price.
	for _, day := range []string{`"2026-01-01", `, ""} {
		redated := strings.Replace(string(file), `"4.1", "2026-09-10", `, `"4.1", `+day, 1)
		if redated == string(file) {
			t.Fatal("the sample table has no dated flash line")
		}
		if _, err = read(context.Background(), s, typed, nil, proposal(redated)); err != nil {
			t.Fatalf("a proposal with another day refused its price: %v", err)
		}
	}
	other := strings.Replace(string(file), "Input: 0.3, CachedRead: dollars(0.006)", "Input: 0.6, CachedRead: dollars(0.006)", 1)
	if other == string(file) {
		t.Fatal("the sample table has no flash line to change")
	}
	if _, err = read(context.Background(), s, typed, nil, proposal(other)); err == nil || !strings.Contains(err.Error(), "flash 4.1: the input price went from 0.02 to 0.3") {
		t.Fatalf("%v", err)
	}

	// A generation the last table lacks is held to the family's newest in
	// it, so a new model's price cannot come in unseen at any size.
	// Here 4.5 is within the bound of its own last price and 5.5 is not
	// within it of 4.5's.
	far := []review.ListedPrice{listed(review.Haiku, "4.5", review.Price{Input: 1, Output: 40})}
	_, err = read(context.Background(), s, far, nil, "")
	if err == nil || !strings.Contains(err.Error(), "haiku 5.5: the output price went from 40 of haiku 4.5 to 0.5") || strings.Contains(err.Error(), "haiku 4.5:") {
		t.Fatalf("%v", err)
	}
	if _, err = read(context.Background(), s, far, []string{"haiku"}, ""); err != nil {
		t.Fatalf("an accepted family was still held to the bound: %v", err)
	}

	// The source's newest must not be older than the one priced before: a
	// reviewer on the family's current model is priced as the first entry.
	ahead := []review.ListedPrice{listed(review.Sonnet, "6", review.Price{Input: 2, Output: 10})}
	_, err = read(context.Background(), s, ahead, nil, "")
	if err == nil || !strings.Contains(err.Error(), "sonnet: the source's newest is claude-sonnet-5.5, older than sonnet 6 priced before") {
		t.Fatalf("%v", err)
	}
	withdrawn, err := read(context.Background(), s, ahead, []string{"sonnet"}, "")
	if err != nil {
		t.Fatal(err)
	}
	// A withdrawn newest is not kept as a retired generation: it would be
	// the first entry, which prices the family's current model.
	if slices.ContainsFunc(withdrawn, func(r row) bool { return r.Name() == "sonnet 6" }) {
		t.Fatalf("the withdrawn sonnet 6 was kept: %v", withdrawn)
	}
	// So is a withdrawal: the proposal has the family from the source's
	// newest on, without the version priced before.
	if _, err = read(context.Background(), s, ahead, nil, proposal(file)); err != nil {
		t.Fatalf("a withdrawal an open proposal holds was refused: %v", err)
	}
}

func TestGenerations(t *testing.T) {
	list := func(ids ...string) []model {
		var out []model
		for i, id := range ids {
			out = append(out, model{ID: id, Created: int64(i)})
		}
		return out
	}
	byName := map[review.Family]family{}
	for _, f := range families {
		byName[f.name] = f
	}
	for name, tc := range map[string]struct {
		family review.Family
		models []model
		want   string
		err    string
	}{
		"newest first, by number": {review.Sol, list("openai/gpt-6.2-sol", "openai/gpt-6.10-sol", "openai/gpt-6-sol", "openai/gpt-6.9-sol"),
			"6.10=gpt-6.10-sol 6.9=gpt-6.9-sol 6.2=gpt-6.2-sol 6=gpt-6-sol", ""},
		// A variant of a model, and other ways to buy one.
		"not a variant":               {review.Sol, list("openai/gpt-6.2-sol", "openai/gpt-6.2-sol-pro", "openai/gpt-6.2-sol:batch", "~openai/gpt-7-sol"), "6.2=gpt-6.2-sol", ""},
		"the vendor's namespace only": {review.Sonnet, list("anthropic/claude-sonnet-5.5", "reseller/claude-sonnet-6", "openai/gpt-6.2-sol"), "5.5=claude-sonnet-5.5", ""},
		// A date read as a version number would put v4's 0731 above v4.1.
		// Within a version, the release the source listed last comes first.
		"a date is not a version": {review.Flash, list("deepseek/deepseek-v4.1-flash", "deepseek/deepseek-v4-flash-0731", "deepseek/deepseek-v4-flash", "deepseek/deepseek-v4.1-flash-1017", "deepseek/deepseek-v4-pro", "deepseek/deepseek-v4-flash-vision-exp"),
			"4.1=deepseek-v4.1-flash-1017,deepseek-v4.1-flash 4=deepseek-v4-flash,deepseek-v4-flash-0731", ""},
		"a fast mode is not the family's":  {review.Opus, list("anthropic/claude-opus-5.5", "anthropic/claude-opus-6-fast"), "5.5=claude-opus-5.5", ""},
		"the pinned model alone":           {review.Kimi, list("moonshotai/kimi-k3.1-pro", "moonshotai/kimi-k3", "moonshotai/kimi-k2.6", "moonshotai/kimi-k3:batch"), "3=kimi-k3", ""},
		"no model of the family":           {review.Terra, list("openai/gpt-6.2-sol", "anthropic/claude-opus-5.5"), "", "terra: the source lists no openai model"},
		"only a variant":                   {review.Terra, list("openai/gpt-6.1-terra-pro"), "", "terra: the source lists no openai model"},
		"a newer model under another name": {review.Sonnet, list("anthropic/claude-sonnet-5.5", "anthropic/claude-6-sonnet"), "", "sonnet: claude-6-sonnet is newer than claude-sonnet-5.5"},
		"a newer variant before its base":  {review.Flash, list("deepseek/deepseek-v4.1-flash", "deepseek/deepseek-v5-flash-preview"), "", "flash: deepseek-v5-flash-preview is newer"},
		"the pinned model is gone":         {review.Kimi, list("moonshotai/kimi-k3.1-pro", "moonshotai/kimi-k3:batch"), "", "kimi: the source does not list moonshotai/kimi-k3"},
	} {
		got, err := generations(byName[tc.family], tc.models)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %+v %v, want an error with %q", name, got, err, tc.err)
			}
			continue
		}
		var parts []string
		for _, g := range got {
			parts = append(parts, g.version+"="+strings.Join(g.ids, ","))
		}
		if err != nil || strings.Join(parts, " ") != tc.want {
			t.Errorf("%s: %q %v, want %q", name, strings.Join(parts, " "), err, tc.want)
		}
	}
}

func TestPriceOf(t *testing.T) {
	flash := families[slices.IndexFunc(families, func(f family) bool { return f.name == review.Flash })]
	parse := func(t *testing.T, text string) []endpoint {
		t.Helper()
		var out []endpoint
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The vendor's own endpoint, not a tier of it or another host. A price
	// written as a number is read like one written as a string, and a cache
	// price the vendor leaves out stays unset.
	p, err := priceOf(flash, "m", parse(t, `[
		{"tag": "deepseek/fast", "pricing": {"prompt": "0.000009", "completion": "0.000009"}},
		{"tag": "cheap/fp4", "pricing": {"prompt": "0.00000002", "completion": "0.0000002"}},
		{"tag": "deepseek", "pricing": {"prompt": "0.0000003", "completion": 0.0000012, "input_cache_read": "0.000000006", "discount": 0}}]`))
	if err != nil || p.String() != "input=0.3,cachedRead=0.006,output=1.2" || p.CachedWrite != nil {
		t.Fatalf("%s %v", p, err)
	}
	// Without the vendor's endpoint there is no list price: other hosts'
	// prices are not read, even when they all agree.
	for name, text := range map[string]string{
		"hosts that agree":  `[{"tag": "cloud-a/global", "pricing": {"prompt": "0.000003", "completion": "0.000015"}}, {"tag": "cloud-b", "pricing": {"prompt": "0.000003", "completion": "0.000015"}}]`,
		"hosts that differ": `[{"tag": "cloud-a", "pricing": {"prompt": "0.000003", "completion": "0.000015"}}, {"tag": "cloud-b", "pricing": {"prompt": "0.000001", "completion": "0.000015"}}]`,
		"no host":           `[]`,
	} {
		if _, err := priceOf(flash, "m", parse(t, text)); !errors.Is(err, errNotSold) {
			t.Errorf("%s: %v, want errNotSold", name, err)
		}
	}
	for name, tc := range map[string]struct{ endpoints, err string }{
		"two endpoints of the vendor": {`[{"tag": "deepseek", "pricing": {"prompt": "1", "completion": "1"}}, {"tag": "deepseek", "pricing": {"prompt": "2", "completion": "2"}}]`, "2 endpoints tagged deepseek"},
		"a free input":                {`[{"tag": "deepseek", "pricing": {"prompt": "0", "completion": "0.000001"}}]`, `input price: "0" is not a positive price`},
		"a negative output":           {`[{"tag": "deepseek", "pricing": {"prompt": "0.000001", "completion": "-0.000001"}}]`, `output price: "-0.000001" is not a positive price`},
		"no output price":             {`[{"tag": "deepseek", "pricing": {"prompt": "0.000001"}}]`, `output price: "" is not a number`},
		"a free cache read":           {`[{"tag": "deepseek", "pricing": {"prompt": "0.000001", "completion": "0.000001", "input_cache_read": "0"}}]`, `cachedRead price: "0" is not a positive price`},
		"a cache write in words":      {`[{"tag": "deepseek", "pricing": {"prompt": "0.000001", "completion": "0.000001", "input_cache_write": "free"}}]`, `cachedWrite price: "free" is not a number`},
	} {
		if _, err := priceOf(flash, "m", parse(t, tc.endpoints)); err == nil || errors.Is(err, errNotSold) || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.err)
		}
	}
	var bad []endpoint
	if err := json.Unmarshal([]byte(`[{"tag": "deepseek", "pricing": {"prompt": {"usd": 1}}}]`), &bad); err == nil {
		t.Error("a price that is an object was read")
	}
}

// A host that charges by the hour reports whichever rate applies when it is
// read. The price taken must be the same at any hour: the highest.
func TestStandardRateIsNotTheHoursRate(t *testing.T) {
	flash := families[slices.IndexFunc(families, func(f family) bool { return f.name == review.Flash })]
	parse := func(pricing string) []endpoint {
		t.Helper()
		var out []endpoint
		if err := json.Unmarshal([]byte(`[{"tag": "deepseek", "pricing": `+pricing+`}]`), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const peak = `"prompt": "0.0000003", "completion": "0.0000012", "input_cache_read": "0.000000006"`
	const offPeak = `"prompt": "0.00000015", "completion": "0.0000006", "input_cache_read": "0.000000003"`
	schedule := `"overrides": [
		{"utc_days": ["saturday", "sunday"], ` + offPeak + `},
		{"utc_start": 100, "utc_end": 400, "utc_days": ["monday"], ` + peak + `},
		{"utc_start": 400, "utc_end": 100, "utc_days": ["monday"], ` + offPeak + `}]`
	for name, pricing := range map[string]string{
		"read off-peak": `{` + offPeak + `, ` + schedule + `}`,
		"read at peak":  `{` + peak + `, ` + schedule + `}`,
		// A long prompt's rate is not the list rate, and an override
		// that names only what changes keeps the rest.
		"a long prompt's rate": `{` + peak + `, "overrides": [{"min_prompt_tokens": 272000, "prompt": "0.0000006", "completion": "0.0000018"}]}`,
		"a partial override":   `{` + offPeak + `, "overrides": [{"utc_start": 0, "utc_end": 100, "prompt": "0.0000003", "completion": "0.0000012", "input_cache_read": "0.000000006"}, {"utc_start": 100, "utc_end": 0, "prompt": "0.00000015"}]}`,
	} {
		p, err := priceOf(flash, "m", parse(pricing))
		if err != nil || p.String() != "input=0.3,cachedRead=0.006,output=1.2" {
			t.Errorf("%s: %s %v", name, p, err)
		}
	}
	for name, tc := range map[string]struct{ pricing, err string }{
		"no highest rate":       {`{` + offPeak + `, "overrides": [{"utc_start": 0, "utc_end": 100, "prompt": "0.0000003", "completion": "0.0000001"}]}`, "have no highest"},
		"an override by both":   {`{` + peak + `, "overrides": [{"utc_start": 0, "utc_end": 100, "min_prompt_tokens": 5, "prompt": "0.0000003"}]}`, "not by time of day alone or by prompt size alone"},
		"an unknown override":   {`{` + peak + `, "overrides": [{"region": "eu", "prompt": "0.0000009"}]}`, "not by time of day alone or by prompt size alone"},
		"an hour's price wrong": {`{` + offPeak + `, "overrides": [{"utc_start": 0, "utc_end": 100, "prompt": "soon"}]}`, "is not a number"},
	} {
		if _, err := priceOf(flash, "m", parse(tc.pricing)); err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "flash: m at deepseek") {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.err)
		}
	}
}

func TestPerMillionIsExact(t *testing.T) {
	for text, want := range map[string]float64{"0.000002": 2, "0.0000003": 0.3, "0.000000006": 0.006, "0.00000125": 1.25, " 1e-7 ": 0.1} {
		if got, err := decimal(text).perMillion(); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", text, got, err, want)
		}
	}
}

func TestBounded(t *testing.T) {
	was := review.Price{Input: 1, CachedRead: usd(0.1), Output: 5}
	for name, tc := range map[string]struct {
		now review.Price
		err string
	}{
		"the same":           {was, ""},
		"ten times is in":    {review.Price{Input: 10, CachedRead: usd(0.01), Output: 0.5}, ""},
		"over ten times up":  {review.Price{Input: 10.5, CachedRead: usd(0.1), Output: 5}, "sol 6.2: the input price went from 1 to 10.5"},
		"over ten times off": {review.Price{Input: 1, CachedRead: usd(0.1), Output: 0.4}, "sol 6.2: the output price went from 5 to 0.4"},
		"a cache price too":  {review.Price{Input: 1, CachedRead: usd(1.5), Output: 5}, "sol 6.2: the cachedRead price went from 0.1 to 1.5"},
		// A price that was unset, or is now, has nothing to compare with.
		"a new cache price":     {review.Price{Input: 1, CachedRead: usd(0.1), CachedWrite: usd(100), Output: 5}, ""},
		"a cache price dropped": {review.Price{Input: 1, Output: 5}, ""},
	} {
		err := bounded(listed(review.Sol, "6.2", tc.now), listed(review.Sol, "6.2", was))
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "-accept sol")) {
			t.Errorf("%s: %v, want %q", name, err, tc.err)
		}
	}
	// A new generation is held to the family's newest before it.
	err := bounded(listed(review.Sol, "7", review.Price{Input: 50, Output: 5}), listed(review.Sol, "6.2", was))
	if err == nil || !strings.Contains(err.Error(), "sol 7: the input price went from 1 of sol 6.2 to 50") {
		t.Errorf("%v", err)
	}
}

// TestSyncWritesOnlyAChange runs the command as the daily job does.
func TestSyncWritesOnlyAChange(t *testing.T) {
	dir := t.TempDir()
	o := options{source: recorded(t) + "/", out: filepath.Join(dir, "list_prices.go"), date: "2027-01-02", summary: filepath.Join(dir, "summary.md")}
	var stdout bytes.Buffer

	// Nothing moved: no file, so the date of the last change stays.
	if err := sync(context.Background(), o, table{"2026-12-03", tableOf(sample)}, &stdout); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(o.out); !os.IsNotExist(err) {
		t.Fatalf("an unchanged table was written: %v", err)
	}
	if summary, _ := os.ReadFile(o.summary); len(summary) != 0 || !strings.Contains(stdout.String(), "list prices of 2026-12-03 are current") {
		t.Fatalf("%q %q", summary, stdout.String())
	}

	// A price, a new generation and a generation's first day each make a
	// change. The day is the earliest the source dates any of the
	// generation's models: DeepSeek's 4.1 before its dated release. An older
	// generation the source no longer lists at all is no change: it keeps
	// its price, after the family's newer ones, so a stored review of an
	// alias from its time keeps that price.
	var last []review.ListedPrice
	for _, r := range sample {
		switch r.Name() {
		case "sonnet 5.5":
			r.Price.Output = 12
		case "flash 4.1":
			r.Since = ""
		case "kimi 3", "terra 6.1":
			continue
		}
		last = append(last, r.ListedPrice)
	}
	last = append(last, listed(review.Flash, "3", review.Price{Input: 0.1, Output: 0.2}))
	if err := sync(context.Background(), o, table{"2026-12-03", last}, &stdout); err != nil {
		t.Fatal(err)
	}
	summary, _ := os.ReadFile(o.summary)
	for _, want := range []string{
		"- `terra 6.1`: new, `input=1,cachedRead=0.05,cachedWrite=1.25,output=5` (`gpt-6.1-terra`)\n",
		"- `sonnet 5.5`: `input=2,cachedRead=0.1,cachedWrite=2.5,output=10`, was `input=2,cachedRead=0.1,cachedWrite=2.5,output=12` (`claude-sonnet-5.5`)\n",
		"- `kimi 3`: new, `input=3,cachedRead=0.3,output=15` (`kimi-k3`)\n",
		"- `flash 4.1`: listed since `2026-09-10`, was `` (`deepseek-v4.1-flash-1017`)\n",
	} {
		if !strings.Contains(string(summary), want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
	if strings.Count(string(summary), "\n") != 4 {
		t.Errorf("the summary lists an entry that did not change:\n%s", summary)
	}
	written, err := os.ReadFile(o.out)
	if err != nil {
		t.Fatal(err)
	}
	kept := tableOf(sample)
	at := slices.IndexFunc(kept, func(l review.ListedPrice) bool { return l.Name() == "flash 4.1" })
	kept = slices.Insert(kept, at+1, listed(review.Flash, "3", review.Price{Input: 0.1, Output: 0.2}))
	want, err := render("2027-01-02", kept)
	if err != nil || !bytes.Equal(written, want) {
		t.Fatalf("%v\n%s", err, written)
	}
	for _, line := range []string{
		"const ListPricesDate = \"2027-01-02\"\n",
		"\t{\"flash\", \"4.1\", \"2026-09-10\", Price{Input: 0.3, CachedRead: dollars(0.006), Output: 1.2}},\n",
		"\t{\"ollama\", \"\", \"\", Price{}},\n}\n",
	} {
		if !strings.Contains(string(written), line) {
			t.Errorf("the file lacks %q:\n%s", line, written)
		}
	}

	// A run that fails writes nothing.
	o.out, o.accept = filepath.Join(dir, "refused.go"), []string{"gemini"}
	if err := sync(context.Background(), o, table{"2026-12-03", last}, &stdout); err == nil || !strings.Contains(err.Error(), `-accept "gemini"`) {
		t.Fatalf("%v", err)
	}
	o.accept = nil
	high := []review.ListedPrice{listed(review.Opus, "5.5", review.Price{Input: 400, Output: 20})}
	if err := sync(context.Background(), o, table{"2026-12-03", high}, &stdout); err == nil {
		t.Fatal("a price a hundred times lower was written")
	}
	if _, err := os.Stat(o.out); !os.IsNotExist(err) {
		t.Fatalf("a refused table was written: %v", err)
	}

	// The table of an open pull request lets its own prices through: an
	// empty file, which is how the job says there is none, lets nothing.
	o.proposed = filepath.Join(dir, "proposed.go")
	if err := sync(context.Background(), o, table{"2026-12-03", high}, &stdout); err == nil {
		t.Fatal("a proposal file that does not exist was not an error")
	}
	if err := os.WriteFile(o.proposed, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sync(context.Background(), o, table{"2026-12-03", high}, &stdout); err == nil || !strings.Contains(err.Error(), "opus 5.5: the input price went from 400 to 4") {
		t.Fatalf("%v", err)
	}
	if err := os.WriteFile(o.proposed, written, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sync(context.Background(), o, table{"2026-12-03", high}, &stdout); err != nil {
		t.Fatalf("a price the open proposal holds was refused: %v", err)
	}
	// The last table had no flash 3 to keep, so the source's table is
	// written: the proposal's prices, without its retired generation.
	again, err := os.ReadFile(o.out)
	fromSource, _ := render("2027-01-02", tableOf(sample))
	if err != nil || string(again) != string(fromSource) {
		t.Fatalf("the table written is not the proposal's: %v\n%s", err, again)
	}
}

// TestSourceFailures covers a source that is down or answers with something
// else: the run fails and names what it could not read.
func TestSourceFailures(t *testing.T) {
	models := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/models" {
			http.ServeFile(w, r, filepath.Join("testdata", "models.json"))
			return true
		}
		return false
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		err     string
	}{
		"the list is down":     {func(w http.ResponseWriter, r *http.Request) { http.Error(w, "busy", http.StatusServiceUnavailable) }, "GET /models: 503"},
		"the list is not JSON": {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) }, "GET /models: invalid character"},
		"a model has no endpoint list": {func(w http.ResponseWriter, r *http.Request) {
			if !models(w, r) {
				http.NotFound(w, r)
			}
		}, "terra: GET /models/openai/gpt-6.1-terra/endpoints: 404"},
		// No host at all for a family's newest model: nothing prices the
		// reviewers that run it, so the run stops.
		"the newest model has no host": {func(w http.ResponseWriter, r *http.Request) {
			if !models(w, r) {
				_, _ = w.Write([]byte(`{"data": {"endpoints": []}}`))
			}
		}, "flash 4.1 (deepseek-v4.1-flash-1017, deepseek-v4.1-flash): the vendor has no endpoint for it"},
	} {
		server := httptest.NewServer(tc.handler)
		_, err := read(context.Background(), source{server.URL, http.DefaultClient}, nil, nil, "")
		server.Close()
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.err)
		}
	}
}

// TestCheckedInTableIsGenerated fails when list_prices.go was edited by
// hand: the file is what render writes for the table it holds, which has
// exactly the families this command reads.
func TestCheckedInTableIsGenerated(t *testing.T) {
	table := review.ListPrices()
	var order []review.Family
	for _, l := range table {
		if len(order) == 0 || order[len(order)-1] != l.Family {
			order = append(order, l.Family)
		}
	}
	var want []review.Family
	for _, f := range families {
		want = append(want, f.name)
	}
	if want = append(want, review.Ollama); !slices.Equal(order, want) {
		t.Fatalf("the table's families are %v, want %v", order, want)
	}
	file, err := render(review.ListPricesDate, table)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join("..", "review", "list_prices.go"))
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may hold the file with CRLF line ends.
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), file) {
		t.Fatalf("internal/review/list_prices.go is not what `go run ./internal/listprices` writes; do not edit it by hand:\n%s", file)
	}
}
