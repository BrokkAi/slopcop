// Command listprices refreshes the built-in reviewer list prices in
// internal/review/list_prices.go from the vendors' published API prices.
//
//	go run ./internal/listprices
//
// The source is OpenRouter's public models API, which needs no key. Its
// model list says which models exist, and a model's endpoint list gives the
// price at each host. The price taken is the one at the vendor's own
// endpoint: the list's headline price is the cheapest host's, which for an
// open-weight model is not what the vendor's API charges.
//
// Every generation of a family that the vendor still sells gets a price, the
// newest first, since a reviewer is priced as the version its model id names.
// A generation the vendor has retired keeps the price the table last had for
// it, whether or not the source still lists the model, so a stored review of
// an alias from its time keeps its price. Only a family's newest, when its
// vendor withdraws it and a person accepts that, leaves the table.
//
// Each generation also records the day the source first listed it, the
// earliest of its models' dates, and keeps the earliest day the table ever
// had for it when the source drops the model that gave it. A reviewer that
// ran on an adapter's alias for the family's current model, such as "opus",
// names no version, and the service prices a stored review of one as the
// newest generation listed by the review's day, so a later release does not
// reprice it.
//
// The file is written only when a price or a generation changed, so its date
// is the day of the last change. Nothing is written, and the command fails,
// when a family's newest model or its vendor's endpoint is missing, a price
// is not a positive number, or a price is more than maxFactor from the last
// run's, a new generation's from the family's newest before. A person who has
// checked such a change lets it through with -accept, for that run. The
// table it writes then waits in a pull request, and -proposed gives later
// runs that table so they do not refuse the same price again.
//
// .github/workflows/list-prices.yml runs it every day and opens a pull
// request when the file changed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/review"
)

const (
	defaultSource = "https://openrouter.ai/api/v1"
	defaultOut    = "internal/review/list_prices.go"
	// maxFactor is how far a price may move between two runs, either way,
	// before a person has to look at it.
	maxFactor = 10
	// maxBody bounds a response: the model list is under a megabyte.
	maxBody = 16 << 20
)

// family says where a reviewer family's models are found at the source.
type family struct {
	name review.Family
	// vendor is the namespace of the vendor's models at the source, and the
	// tag of the vendor's own endpoint.
	vendor string
	// plain matches the ids the vendor gives the family's models, without
	// the namespace. A variant of a model, such as a "-pro" or an
	// experimental one, is priced on its own and is not what a reviewer
	// runs, so it does not match.
	plain *regexp.Regexp
}

// families are the families with prices to read, in the order they are
// written. Gemini and Grok are left out: their reviewers choose among models
// of one family and one version that cost different amounts (Gemini's Flash
// and Pro) or that the source does not list (grok-build), so no price is
// theirs by family and version.
var families = []family{
	{review.Terra, "openai", regexp.MustCompile(`^gpt-[0-9]+(\.[0-9]+)?-terra$`)},
	{review.Sol, "openai", regexp.MustCompile(`^gpt-[0-9]+(\.[0-9]+)?-sol$`)},
	// DeepSeek also lists a release under its date, such as
	// deepseek-v4.1-flash-1017; dsh's deepseek-flash is the newest of them.
	{review.Flash, "deepseek", regexp.MustCompile(`^deepseek-v[0-9]+(\.[0-9]+)?-flash(-[0-9]{4})?$`)},
	{review.Haiku, "anthropic", regexp.MustCompile(`^claude-haiku-[0-9]+(\.[0-9]+)?$`)},
	{review.Sonnet, "anthropic", regexp.MustCompile(`^claude-sonnet-[0-9]+(\.[0-9]+)?$`)},
	{review.Opus, "anthropic", regexp.MustCompile(`^claude-opus-[0-9]+(\.[0-9]+)?$`)},
	// The Kimi reviewer runs one pinned model, whatever else Moonshot lists.
	{review.Kimi, "moonshotai", nil},
}

// model is an entry of the source's model list.
type model struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
}

// endpoint is one host of a model.
type endpoint struct {
	Tag     string  `json:"tag"`
	Pricing pricing `json:"pricing"`
}

// pricing is a host's price of a model: the rate in effect when it was read,
// and the other rates the host charges.
type pricing struct {
	rate
	Overrides []override `json:"overrides"`
}

// rate is one set of prices, in US dollars per token.
type rate struct {
	Prompt          decimal `json:"prompt"`
	Completion      decimal `json:"completion"`
	InputCacheRead  decimal `json:"input_cache_read"`
	InputCacheWrite decimal `json:"input_cache_write"`
}

// override is a rate a host charges instead of its headline one: at some
// hours or days (a vendor's off-peak discount), or for a prompt of at least
// some size.
type override struct {
	rate
	UTCDays         []string `json:"utc_days"`
	UTCStart        *int     `json:"utc_start"`
	UTCEnd          *int     `json:"utc_end"`
	MinPromptTokens *int     `json:"min_prompt_tokens"`
}

// standard is the host's list rate: the one for a prompt of ordinary size at
// the hours it charges most. The headline rate of a host that charges by the
// hour is whichever applied when the source was read, so it is not used as
// it is: a run at another hour would read another price. The rate for a long
// prompt is left out, so such a request is costed at the ordinary rate. An
// override of any other kind is refused: what it changes is not known.
func (p pricing) standard() (rate, error) {
	top := p.rate
	for _, o := range p.Overrides {
		timed := o.UTCDays != nil || o.UTCStart != nil || o.UTCEnd != nil
		sized := o.MinPromptTokens != nil
		switch {
		case timed == sized:
			return rate{}, errors.New("it has a price override that is not by time of day alone or by prompt size alone")
		case sized:
			continue
		}
		// A field the override leaves out keeps the headline's.
		at := o.rate
		for _, f := range []struct{ to, from *decimal }{
			{&at.Prompt, &p.Prompt}, {&at.Completion, &p.Completion},
			{&at.InputCacheRead, &p.InputCacheRead}, {&at.InputCacheWrite, &p.InputCacheWrite},
		} {
			if *f.to == "" {
				*f.to = *f.from
			}
		}
		above, below, err := compare(at, top)
		if err != nil {
			return rate{}, err
		}
		// Dearer in one price and cheaper in another: neither is the
		// standard one.
		if above && below {
			return rate{}, errors.New("its prices by time of day have no highest: one is dearer for input and cheaper for output or cache")
		}
		if above {
			top = at
		}
	}
	return top, nil
}

// compare says whether any price of a is above b's, and whether any is below.
// A price only one of them has is not compared.
func compare(a, b rate) (above, below bool, err error) {
	for _, pair := range [][2]decimal{
		{a.Prompt, b.Prompt}, {a.Completion, b.Completion},
		{a.InputCacheRead, b.InputCacheRead}, {a.InputCacheWrite, b.InputCacheWrite},
	} {
		if pair[0] == "" || pair[1] == "" {
			continue
		}
		x, ok := new(big.Rat).SetString(strings.TrimSpace(string(pair[0])))
		y, ok2 := new(big.Rat).SetString(strings.TrimSpace(string(pair[1])))
		if !ok || !ok2 {
			return false, false, fmt.Errorf("a price by time of day is not a number: %q, %q", string(pair[0]), string(pair[1]))
		}
		switch x.Cmp(y) {
		case 1:
			above = true
		case -1:
			below = true
		}
	}
	return above, below, nil
}

// decimal is a price as the source writes it: a string, though a number is
// read too. It is empty when the source gives none.
type decimal string

func (d *decimal) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*d = decimal(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("a price is neither a string nor a number: %s", b)
	}
	*d = decimal(n)
	return nil
}

// perMillion converts a per-token price to dollars per million tokens. The
// arithmetic is exact, so "0.000002" is 2 and not 2.0000000000000004.
func (d decimal) perMillion() (float64, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(string(d)))
	if !ok {
		return 0, fmt.Errorf("%q is not a number", string(d))
	}
	n, _ := r.Mul(r, big.NewRat(1_000_000, 1)).Float64()
	if n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, fmt.Errorf("%q is not a positive price", string(d))
	}
	return n, nil
}

// generation is the models of one version of a family.
type generation struct {
	// version is as review.ModelVersion reads it from a model id, which is
	// how a reviewer's model finds its price again.
	version string
	// ids are the models' names without the namespace, the one the source
	// listed last first. Only DeepSeek lists more than one, a release under
	// each of its dates.
	ids []string
	// since is the day the source first listed one of the models, empty
	// when it gives no date.
	since string
}

// day is the UTC day of a source's model date, which counts seconds since
// 1970; empty for none.
func day(created int64) string {
	if created <= 0 {
		return ""
	}
	return time.Unix(created, 0).UTC().Format(time.DateOnly)
}

// earlier is the earlier of two days, either of which may be empty.
func earlier(a, b string) string {
	if a == "" || b != "" && b < a {
		return b
	}
	return a
}

// newer orders versions such as "6.10" and "6.9" by their numbers.
func newer(a, b string) int {
	numbers := func(v string) []int {
		var out []int
		for _, part := range strings.Split(v, ".") {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(numbers(a), numbers(b))
}

// generations finds a family's models among the source's, newest version
// first: the adapter's pinned model alone, else every plain model of the
// family.
func generations(f family, models []model) ([]generation, error) {
	prefix := f.vendor + "/"
	if pinned, ok := review.PinnedModel(f.name); ok {
		at := slices.IndexFunc(models, func(m model) bool { return m.ID == prefix+pinned })
		if at < 0 {
			return nil, fmt.Errorf("%s: the source does not list %s%s, the model the reviewer runs", f.name, prefix, pinned)
		}
		return []generation{{review.ModelVersion(pinned), []string{pinned}, day(models[at].Created)}}, nil
	}
	var plain []model
	odd := ""
	for _, m := range models {
		id, ok := strings.CutPrefix(m.ID, prefix)
		// A ":" marks another way to buy a model, such as its batch price,
		// and a "~" an alias.
		if !ok || strings.ContainsAny(m.ID, ":~") {
			continue
		}
		// The classifier is the one a reviewer picks its model with, so a
		// price cannot go to a model the CLI would not count as the family's.
		if got, ok := review.FamilyOf(id); !ok || got != f.name {
			continue
		}
		if f.plain.MatchString(id) {
			plain = append(plain, model{id, m.Created})
		} else if odd == "" || newer(review.ModelVersion(id), review.ModelVersion(odd)) > 0 {
			odd = id
		}
	}
	if len(plain) == 0 {
		return nil, fmt.Errorf("%s: the source lists no %s model named like %s", f.name, f.vendor, f.plain)
	}
	// Newest version first, and within a version the model listed last.
	slices.SortStableFunc(plain, func(a, b model) int {
		if byVersion := newer(review.ModelVersion(b.ID), review.ModelVersion(a.ID)); byVersion != 0 {
			return byVersion
		}
		switch {
		case b.Created > a.Created:
			return 1
		case b.Created < a.Created:
			return -1
		}
		return 0
	})
	// A newer model under a name this command does not know is either a
	// variant listed before its base model or a new naming scheme. Guessing
	// would price the family's current model wrongly either way.
	if odd != "" && newer(review.ModelVersion(odd), review.ModelVersion(plain[0].ID)) > 0 {
		return nil, fmt.Errorf("%s: %s is newer than %s and is not named like %s; add it to the families in internal/listprices if a reviewer runs it", f.name, odd, plain[0].ID, f.plain)
	}
	var out []generation
	for _, m := range plain {
		version := review.ModelVersion(m.ID)
		if n := len(out); n > 0 && out[n-1].version == version {
			out[n-1].ids = append(out[n-1].ids, m.ID)
			out[n-1].since = earlier(out[n-1].since, day(m.Created))
			continue
		}
		out = append(out, generation{version, []string{m.ID}, day(m.Created)})
	}
	return out, nil
}

// errNotSold marks a model its vendor has no endpoint for. Another host's
// price is not the vendor's list price, however many hosts agree on it, so
// none is read.
var errNotSold = errors.New("the vendor has no endpoint for it")

// priceOf reads a model's price from its hosts: the standard rate of the
// vendor's own endpoint, and errNotSold without one. A cache price the
// vendor does not publish stays unset, which costs cached tokens at the
// input price.
func priceOf(f family, id string, endpoints []endpoint) (review.Price, error) {
	var own []rate
	for _, e := range endpoints {
		if e.Tag != f.vendor {
			continue
		}
		r, err := e.Pricing.standard()
		if err != nil {
			return review.Price{}, fmt.Errorf("%s: %s at %s: %w", f.name, id, e.Tag, err)
		}
		own = append(own, r)
	}
	switch len(own) {
	case 0:
		return review.Price{}, fmt.Errorf("%s: %s: %w", f.name, id, errNotSold)
	case 1:
	default:
		return review.Price{}, fmt.Errorf("%s: %s has %d endpoints tagged %s, want the vendor's one", f.name, id, len(own), f.vendor)
	}
	var p review.Price
	var errs []error
	read := func(field string, d decimal, required bool) *float64 {
		if d == "" && !required {
			return nil
		}
		n, err := d.perMillion()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %s %s price: %w", f.name, id, field, err))
			return nil
		}
		return &n
	}
	if n := read("input", own[0].Prompt, true); n != nil {
		p.Input = *n
	}
	if n := read("output", own[0].Completion, true); n != nil {
		p.Output = *n
	}
	p.CachedRead = read("cachedRead", own[0].InputCacheRead, false)
	p.CachedWrite = read("cachedWrite", own[0].InputCacheWrite, false)
	return p, errors.Join(errs...)
}

// bounded refuses a price more than maxFactor from the one before: a slip at
// the source, or a model that is not the one priced before. before is the
// generation's own last price, or for a new generation the family's newest.
func bounded(l review.ListedPrice, before review.ListedPrice) error {
	parts := func(p review.Price) []*float64 { return []*float64{&p.Input, p.CachedRead, p.CachedWrite, &p.Output} }
	since := ""
	if before.Version != l.Version {
		since = " of " + before.Name()
	}
	var errs []error
	old := parts(before.Price)
	for i, value := range parts(l.Price) {
		// A price that was unset, or is now, has nothing to compare with.
		if value == nil || old[i] == nil || *old[i] <= 0 {
			continue
		}
		if now, was := *value, *old[i]; now > was*maxFactor || now*maxFactor < was {
			errs = append(errs, fmt.Errorf("%s: the %s price went from %s%s to %s, more than %dx; check it at the vendor, then run again with -accept %s",
				l.Name(), []string{"input", "cachedRead", "cachedWrite", "output"}[i], number(was), since, number(now), maxFactor, l.Family))
		}
	}
	return errors.Join(errs...)
}

// row is one generation's entry in the generated table.
type row struct {
	review.ListedPrice
	// model is the model the price was read from; empty for a free family.
	model string
}

// source reads the models API.
type source struct {
	base   string
	client *http.Client
}

func (s source) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("GET %s: the response is over %d bytes", path, maxBody)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

// modelID is the shape of a model's name without its namespace. The name
// goes into a URL and a pull request, so nothing else is let in.
var modelID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// price reads the price of one generation: that of the first of its models
// with one. errNotSold means none has.
func (s source) price(ctx context.Context, f family, g generation) (row, error) {
	for _, id := range g.ids {
		if !modelID.MatchString(id) {
			return row{}, fmt.Errorf("%s: %q is not a model id", f.name, id)
		}
		var detail struct {
			Data struct {
				Endpoints []endpoint `json:"endpoints"`
			} `json:"data"`
		}
		if err := s.get(ctx, "/models/"+f.vendor+"/"+id+"/endpoints", &detail); err != nil {
			return row{}, fmt.Errorf("%s: %w", f.name, err)
		}
		price, err := priceOf(f, id, detail.Data.Endpoints)
		if errors.Is(err, errNotSold) {
			continue
		}
		return row{review.ListedPrice{Family: f.name, Version: g.version, Since: g.since, Price: price}, id}, err
	}
	return row{}, fmt.Errorf("%s %s (%s): %w", f.name, g.version, strings.Join(g.ids, ", "), errNotSold)
}

// find is the entry of one generation in a table.
func find(table []review.ListedPrice, f review.Family, version string) (review.ListedPrice, bool) {
	i := slices.IndexFunc(table, func(l review.ListedPrice) bool { return l.Family == f && l.Version == version })
	if i < 0 {
		return review.ListedPrice{}, false
	}
	return table[i], true
}

// proposal is the text of a table this command wrote that is waiting to be
// read: the file of the daily job's open pull request, or empty. What it
// already holds has passed the bound or been accepted by a person, and that
// person reads it before it merges. So a later run does not refuse it again,
// which without this every run would until the pull request merged: an
// acceptance is given to one run. The text is only searched, never compiled.
type proposal string

// prices says whether the proposal gives a generation exactly this price,
// whatever day it says the generation was first listed: the day does not
// need a person's acceptance, and a proposal from before the days were
// recorded has none.
func (p proposal) prices(l review.ListedPrice) bool {
	start := fmt.Sprintf("\t{%q, %q, ", string(l.Family), l.Version)
	for _, line := range strings.Split(string(p), "\n") {
		if strings.HasPrefix(line, start) && strings.HasSuffix(line, " "+priceLiteral(l)+"},") {
			return true
		}
	}
	return false
}

// lists says whether the proposal has a generation at all.
func (p proposal) lists(f review.Family, version string) bool {
	return strings.Contains(string(p), fmt.Sprintf("\n\t{%q, %q, ", string(f), version))
}

// read builds the table from the source. It reports every family that
// cannot be priced, not only the first.
func read(ctx context.Context, s source, last []review.ListedPrice, accept []string, open proposal) ([]row, error) {
	var list struct {
		Data []model `json:"data"`
	}
	if err := s.get(ctx, "/models", &list); err != nil {
		return nil, err
	}
	var rows []row
	var errs []error
	for _, f := range families {
		accepted := slices.Contains(accept, string(f.name))
		all, err := generations(f, list.Data)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// A reviewer whose model id names no version is priced as the first
		// entry, so the family's current model must not fall back a version
		// because the source stopped listing the newest.
		was := slices.IndexFunc(last, func(l review.ListedPrice) bool { return l.Family == f.name })
		// An open proposal that already leaves the old newest out, for the
		// source's newest, came from a run a person accepted.
		withdrawn := was >= 0 && open.lists(f.name, all[0].version) && !open.lists(f.name, last[was].Version)
		if was >= 0 && !accepted && !withdrawn && newer(all[0].version, last[was].Version) < 0 {
			errs = append(errs, fmt.Errorf("%s: the source's newest is %s, older than %s priced before; if the vendor withdrew it, run again with -accept %s", f.name, all[0].ids[0], last[was].Name(), f.name))
			continue
		}
		start := len(rows)
		for i, g := range all {
			r, err := s.price(ctx, f, g)
			// A vendor stops selling an old generation; the newest it must
			// sell. While another host still serves the old one, an adapter
			// may still offer it, so it keeps the last price its vendor
			// listed. One the table never had has no such price, and none
			// is made up from the other hosts'.
			if errors.Is(err, errNotSold) && i > 0 {
				if kept, ok := find(last, f.name, g.version); ok {
					kept.Since = earlier(kept.Since, g.since)
					rows = append(rows, row{ListedPrice: kept})
				}
				continue
			}
			if err == nil && !accepted && !open.prices(r.ListedPrice) {
				// A generation priced before is held to its own last price. A
				// new one has none, so it is held to the family's newest
				// before: generations differ, but not by more than the bound
				// without a person looking.
				before, ok := find(last, f.name, g.version)
				if !ok && was >= 0 {
					before, ok = last[was], true
				}
				if ok {
					err = bounded(r.ListedPrice, before)
				}
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			// A generation keeps the first day it was ever listed: the
			// source may drop the model that gave it, and a stored review of
			// an alias from before would then be priced as an older one.
			if before, ok := find(last, f.name, g.version); ok {
				r.Since = earlier(r.Since, before.Since)
			}
			rows = append(rows, r)
		}
		// A generation the source no longer lists at all stays with the last
		// price and day the table had for it: a stored review of an alias
		// from its time is priced as it, not as an older one. One newer than
		// the source's newest was withdrawn, which a person accepted above,
		// and leaves the table.
		for _, l := range last {
			listed := slices.ContainsFunc(all, func(g generation) bool { return g.version == l.Version })
			if l.Family == f.name && !listed && newer(l.Version, all[0].version) < 0 {
				rows = append(rows, row{ListedPrice: l})
			}
		}
		slices.SortStableFunc(rows[start:], func(a, b row) int { return newer(b.Version, a.Version) })
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	// A model on the user's own machine is free, whatever its version.
	return append(rows, row{ListedPrice: review.ListedPrice{Family: review.Ollama}}), nil
}

func number(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// render writes the table as the Go file the review package compiles in.
func render(date string, table []review.ListedPrice) ([]byte, error) {
	var b strings.Builder
	b.WriteString("// Code generated by go run ./internal/listprices; DO NOT EDIT.\n\npackage review\n\n")
	b.WriteString("// ListPricesDate is the day the list prices below last changed. A daily job\n// reads them again, and writes this file only when one differs.\n")
	fmt.Fprintf(&b, "const ListPricesDate = %q\n\n", date)
	b.WriteString(`// listPrices are the vendors' published API prices, in US dollars per million
// tokens, of each generation of a family a reviewer may run on: the newest
// first, which is the one the family's own adapter reviews on, then the older
// ones another adapter, such as Copilot, may still offer. Generations differ
// in price, so one's price is never used for another. Since is the day the
// source first listed a generation. A model on the user's own machine costs
// nothing. Gemini and Grok are left out: their reviewers choose among models
// that cost different amounts.
`)
	b.WriteString("var listPrices = []ListedPrice{\n")
	for _, l := range table {
		b.WriteString(entry(l) + "\n")
	}
	b.WriteString("}\n")
	return format.Source([]byte(b.String()))
}

// entry is a generation's line of the table, as gofmt leaves it but for the
// indent.
func entry(l review.ListedPrice) string {
	return fmt.Sprintf("{%q, %q, %q, %s},", string(l.Family), l.Version, l.Since, priceLiteral(l))
}

// priceLiteral is the Price literal of an entry.
func priceLiteral(l review.ListedPrice) string {
	var parts []string
	if l.Price.String() != (review.Price{}).String() {
		parts = append(parts, "Input: "+number(l.Price.Input))
		if l.Price.CachedRead != nil {
			parts = append(parts, "CachedRead: dollars("+number(*l.Price.CachedRead)+")")
		}
		if l.Price.CachedWrite != nil {
			parts = append(parts, "CachedWrite: dollars("+number(*l.Price.CachedWrite)+")")
		}
		parts = append(parts, "Output: "+number(l.Price.Output))
	}
	return "Price{" + strings.Join(parts, ", ") + "}"
}

// changes lists what differs from the last table, as Markdown for a pull
// request; it is empty when nothing does.
func changes(rows []row, last []review.ListedPrice) string {
	var b strings.Builder
	for _, r := range rows {
		was, listed := find(last, r.Family, r.Version)
		switch {
		case !listed:
			fmt.Fprintf(&b, "- `%s`: new, `%s` (`%s`)\n", r.Name(), r.Price, r.model)
		case was.Price.String() != r.Price.String():
			fmt.Fprintf(&b, "- `%s`: `%s`, was `%s` (`%s`)\n", r.Name(), r.Price, was.Price, r.model)
		case was.Since != r.Since:
			fmt.Fprintf(&b, "- `%s`: listed since `%s`, was `%s` (`%s`)\n", r.Name(), r.Since, was.Since, r.model)
		}
	}
	for _, l := range last {
		if !slices.ContainsFunc(rows, func(r row) bool { return r.Family == l.Family && r.Version == l.Version }) {
			fmt.Fprintf(&b, "- `%s`: dropped, the source no longer lists it; was `%s`\n", l.Name(), l.Price)
		}
	}
	return b.String()
}

// options are what a run was asked to do.
type options struct {
	source  string
	out     string
	date    string
	accept  []string
	summary string
	// proposed is the file of a table already waiting in a pull request.
	proposed string
}

// table is the price table of the last run.
type table struct {
	date   string
	prices []review.ListedPrice
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("listprices", flag.ContinueOnError)
	var o options
	flags.StringVar(&o.source, "source", defaultSource, "base URL of the models API")
	flags.StringVar(&o.out, "out", defaultOut, "the Go file to write")
	flags.StringVar(&o.date, "date", time.Now().UTC().Format(time.DateOnly), "the day to record when a price changed")
	accepted := flags.String("accept", "", "families whose prices may move by more than the bound, or whose newest model may be withdrawn, in this run, comma separated")
	flags.StringVar(&o.summary, "summary", "", "also write the list of changes, as Markdown, to this file")
	flags.StringVar(&o.proposed, "proposed", "", "a table this command wrote that waits in an open pull request: a price it already holds is not held to the bound again")
	if err := flags.Parse(args); err != nil {
		return err
	}
	for _, name := range strings.Split(*accepted, ",") {
		if name = strings.TrimSpace(name); name != "" {
			o.accept = append(o.accept, name)
		}
	}
	return sync(ctx, o, table{review.ListPricesDate, review.ListPrices()}, stdout)
}

// sync reads the prices and writes the file when they differ from the last
// table's.
func sync(ctx context.Context, o options, last table, stdout io.Writer) error {
	if _, err := time.Parse(time.DateOnly, o.date); err != nil {
		return fmt.Errorf("-date %q is not a day such as 2026-12-03", o.date)
	}
	for _, name := range o.accept {
		if !slices.ContainsFunc(families, func(f family) bool { return string(f.name) == name }) {
			return fmt.Errorf("-accept %q is not a family with list prices to read", name)
		}
	}
	var open proposal
	if o.proposed != "" {
		text, err := os.ReadFile(o.proposed)
		if err != nil {
			return err
		}
		open = proposal(text)
	}
	rows, err := read(ctx, source{strings.TrimRight(o.source, "/"), &http.Client{Timeout: time.Minute}}, last.prices, o.accept, open)
	if err != nil {
		return err
	}
	changed := changes(rows, last.prices)
	if o.summary != "" {
		if err := os.WriteFile(o.summary, []byte(changed), 0o644); err != nil {
			return err
		}
	}
	if changed == "" {
		fmt.Fprintf(stdout, "The list prices of %s are current.\n", last.date)
		return nil
	}
	listed := make([]review.ListedPrice, len(rows))
	for i, r := range rows {
		listed[i] = r.ListedPrice
	}
	file, err := render(o.date, listed)
	if err != nil {
		return err
	}
	if err := os.WriteFile(o.out, file, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote %s:\n%s", o.out, changed)
	return nil
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "listprices:", err)
		os.Exit(1)
	}
}
