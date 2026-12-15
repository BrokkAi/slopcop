package review

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func modelOption(current string, values ...string) *acp.SessionConfigOptionSelect {
	m := acp.SessionConfigSelectOptionsUngrouped{}
	for _, v := range values {
		m = append(m, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(v), Name: v})
	}
	return &acp.SessionConfigOptionSelect{Id: "model", CurrentValue: acp.SessionConfigValueId(current), Options: acp.SessionConfigSelectOptions{Ungrouped: &m}}
}

func TestCheckModelPinsOnlyAModelOfItsFamily(t *testing.T) {
	for _, tc := range []struct {
		f     Family
		model string
		want  string
	}{
		{Sol, "gpt-5.6-sol", ""},
		{Terra, "gpt-6.1-terra", ""},
		{Opus, "claude-opus-5-1", ""},
		// Variants left out of the newest-model choice may be pinned.
		{Opus, "claude-opus-5.5-fast", ""},
		{Grok, "grok-4.20-0309-reasoning", ""},
		{Gemini, "gemini-3.1-flash-lite", ""},
		{Sonnet, "claude-opus-5.5-fast", "is not a sonnet model"},
		{Flash, "gemini-3.1-flash-lite", "is not a flash model"},
		{Flash, "deepseek-v4-pro", "is not a flash model"},
		{Sol, "gpt-6-astra", "is not a sol model"},
		{Sol, "gpt-6.1-terra", "is a terra model, not a sol model"},
		{Haiku, "gpt-5.6-sol", "is a sol model, not a haiku model"},
		{Sol, "vendor/model", "is not a sol model"},
		{"nope", "gpt-5.6-sol", "unknown review family"},
	} {
		err := CheckModel(tc.f, tc.model)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("CheckModel(%s, %s) = %v, want %q", tc.f, tc.model, err, tc.want)
		}
	}
}

func TestPickModel(t *testing.T) {
	listed := modelOption("gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-5.6-sol")
	// Unset: the newest of the family.
	if m, sel, err := pickModel(Sol, "", codexAdapter, listed); m != "gpt-6.1-sol" || !sel || err != nil {
		t.Errorf("unset: %q %v %v", m, sel, err)
	}
	// A listed pin is selected, though a newer model is listed.
	if m, sel, err := pickModel(Sol, "gpt-5.6-sol", codexAdapter, listed); m != "gpt-5.6-sol" || !sel || err != nil {
		t.Errorf("listed pin: %q %v %v", m, sel, err)
	}
	// A Codex session that started on the pin stays on it.
	if m, sel, err := pickModel(Sol, "gpt-6.1-sol", codexAdapter, listed); m != "gpt-6.1-sol" || sel || err != nil {
		t.Errorf("pin Codex started on: %q %v %v", m, sel, err)
	}
	// Codex runs an unlisted pin the session started on; nothing selects it.
	unlisted := modelOption("gpt-5.5-sol", "gpt-6.1-terra", "gpt-6.1-sol")
	if m, sel, err := pickModel(Sol, "gpt-5.5-sol", codexAdapter, unlisted); m != "gpt-5.5-sol" || sel || err != nil {
		t.Errorf("unlisted pin Codex started: %q %v %v", m, sel, err)
	}
	// Never another model in its place.
	if _, _, err := pickModel(Sol, "gpt-5.5-sol", codexAdapter, listed); err == nil || !strings.Contains(err.Error(), "review.models.sol") || !strings.Contains(err.Error(), "Codex started gpt-6.1-sol") {
		t.Errorf("unlisted pin Codex did not start: %v", err)
	}
	if _, _, err := pickModel(Sol, "gpt-5.5-sol", codexAdapter, nil); err == nil || !strings.Contains(err.Error(), "no model it named") {
		t.Errorf("Codex with no model option: %v", err)
	}
	claude := modelOption("default", "haiku", "sonnet", "opus")
	if _, _, err := pickModel(Opus, "claude-opus-4-1", claudeAdapter, claude); err == nil || !strings.Contains(err.Error(), "review.models.opus") || !strings.Contains(err.Error(), "it lists opus") {
		t.Errorf("unlisted pin elsewhere: %v", err)
	}
}

func TestCodexEnvironmentStartsOnThePin(t *testing.T) {
	config := func(env []string) map[string]any {
		t.Helper()
		for _, v := range env {
			if raw, ok := strings.CutPrefix(v, "CODEX_CONFIG="); ok {
				var c map[string]any
				if err := json.Unmarshal([]byte(raw), &c); err != nil {
					t.Fatal(err)
				}
				return c
			}
		}
		t.Fatal("no CODEX_CONFIG")
		return nil
	}
	c := config(codexEnvironment([]string{`CODEX_CONFIG={"model":"gpt-6.1-sol"}`}, nil, "gpt-5.6-sol", "xhigh"))
	if c["model"] != "gpt-5.6-sol" || c["model_reasoning_effort"] != "xhigh" {
		t.Errorf("pinned: %v", c)
	}
	// Without a pin, the user's own CODEX_CONFIG is left as it is.
	c = config(codexEnvironment([]string{`CODEX_CONFIG={"model":"gpt-6.1-sol"}`}, nil, "", "high"))
	if c["model"] != "gpt-6.1-sol" || c["model_reasoning_effort"] != nil {
		t.Errorf("unpinned: %v", c)
	}
}

func TestCopilotPicksThePin(t *testing.T) {
	models := []acp.SessionConfigSelectOption{
		{Value: "auto"}, {Value: "gpt-6.2-sol"}, {Value: "gpt-5.6-sol"},
		{Value: "claude-opus-5.1", Meta: map[string]any{"copilotEnablement": "disabled"}},
	}
	c := newCopilotCatalog(nil)
	if m, auto, err := c.pick(Sol, "gpt-5.6-sol", models); m != "gpt-5.6-sol" || auto || err != nil {
		t.Errorf("listed pin: %q %v %v", m, auto, err)
	}
	if _, _, err := c.pick(Opus, "claude-opus-5.1", models); err == nil || !strings.Contains(err.Error(), "not enabled") || !strings.Contains(err.Error(), "review.models.opus") {
		t.Errorf("disabled pin: %v", err)
	}
	if _, _, err := c.pick(Sol, "gpt-5.5-sol", models); err == nil || !strings.Contains(err.Error(), "review.models.sol") {
		t.Errorf("absent pin: %v", err)
	}
}

func pinnedOptions(root string, models map[Family]string, codex []string, trace string) Options {
	return Options{Root: root, Settings: Settings{Reviewers: []Family{Sol, Flash}, Models: models, Adapters: map[string][]string{
		"codex": codex,
		"dsh":   fakeAdapter("clean", "deepseek-flash", trace),
	}}}
}

// TestPinnedModelReviews checks that the reviewer runs the pinned model and
// the report names it, whether Codex lists it or only starts on it.
func TestPinnedModelReviews(t *testing.T) {
	for _, tc := range []struct{ name, listed string }{
		{"listed", "gpt-6.1-sol,gpt-5.6-sol"},
		// Codex offers no effort option for a model it does not list, and
		// refuses an effort request for it.
		{"unlisted", "gpt-6.1-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, c, store := reviewRepo(t)
			trace := filepath.Join(t.TempDir(), "trace")
			codex := append(fakeAdapter("clean", "", trace), "--fake-models="+tc.listed, "--fake-codex-config")
			v := Run(context.Background(), store, c, pinnedOptions(root, map[Family]string{Sol: "gpt-5.6-sol"}, codex, trace))
			if v.Status != StatusClean || v.Reviewers[0].Model != "gpt-5.6-sol" || v.Reviewers[0].Effort != "high" {
				t.Fatalf("%+v", v)
			}
		})
	}
}

// TestPinnedModelThatCannotRunFails checks that a pin the adapter does not
// offer fails its reviewer, naming the model and the setting, instead of
// reviewing with another model.
func TestPinnedModelThatCannotRunFails(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	o := pinnedOptions(root, map[Family]string{Flash: "deepseek-v3-flash"}, append(fakeAdapter("clean", "", trace), "--fake-models=gpt-6.1-sol"), trace)
	o.Settings.Adapters["dsh"] = append(fakeAdapter("clean", "", trace), "--fake-models=deepseek-v4-flash")
	v := Run(context.Background(), store, c, o)
	r := v.Reviewers[1]
	if v.Status != StatusFailed || r.Status != StatusFailed || r.Model == "deepseek-v4-flash" || !strings.Contains(r.Error, "deepseek-v3-flash") || !strings.Contains(r.Error, "review.models.flash") {
		t.Fatalf("%+v", v)
	}
}

// TestChangedPinRunsTheReviewAgain checks that a review is reused under the
// same pin only.
func TestChangedPinRunsTheReviewAgain(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	codex := append(fakeAdapter("clean", "", trace), "--fake-models=gpt-6.1-sol,gpt-5.6-sol,gpt-5.5-sol", "--fake-codex-config")
	run := func(models map[Family]string) Verdict {
		t.Helper()
		v := Run(context.Background(), store, c, pinnedOptions(root, models, codex, trace))
		if v.Status != StatusClean {
			t.Fatalf("%+v", v)
		}
		return v
	}
	if v := run(nil); v.Reused || v.Reviewers[0].Model != "gpt-6.1-sol" {
		t.Fatalf("unpinned: %+v", v)
	}
	if v := run(nil); !v.Reused {
		t.Fatal("the same review was not reused")
	}
	if v := run(map[Family]string{Sol: "gpt-5.6-sol"}); v.Reused || v.Reviewers[0].Model != "gpt-5.6-sol" {
		t.Fatalf("pinned: %+v", v)
	}
	if v := run(map[Family]string{Sol: "gpt-5.6-sol"}); !v.Reused {
		t.Fatal("the same pin was not reused")
	}
	if v := run(map[Family]string{Sol: "gpt-5.5-sol"}); v.Reused || v.Reviewers[0].Model != "gpt-5.5-sol" {
		t.Fatalf("changed pin: %+v", v)
	}
	if v := run(nil); v.Reused {
		t.Fatal("unpinning reused the pinned review")
	}
}

// TestPinnedModelThatAnswersInProseNamesThePin checks that a reviewer on a
// pinned model that fails points at the pin: Codex starts on a model it
// cannot run and answers in prose.
func TestPinnedModelThatAnswersInProseNamesThePin(t *testing.T) {
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	codex := append(fakeAdapter("prose-clean", "", trace), "--fake-models=gpt-6.1-sol", "--fake-codex-config")
	v := Run(context.Background(), store, c, pinnedOptions(root, map[Family]string{Sol: "gpt-4.9-sol"}, codex, trace))
	r := v.Reviewers[0]
	if r.Status != StatusFailed || r.Model != "gpt-4.9-sol" || !strings.Contains(r.Error, "pinned in review.models.sol") {
		t.Fatalf("%+v", r)
	}
}

// TestUnpinnedReviewIgnoresTheUsersCodexModel checks that, without a pin,
// a CODEX_CONFIG model of the user's own does not stop the reviewer from
// switching to the newest model and selecting its effort.
func TestUnpinnedReviewIgnoresTheUsersCodexModel(t *testing.T) {
	t.Setenv("CODEX_CONFIG", `{"model":"gpt-5.6-sol"}`)
	root, c, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	codex := append(fakeAdapter("clean", "", trace), "--fake-models=gpt-6.1-sol", "--fake-codex-config")
	v := Run(context.Background(), store, c, pinnedOptions(root, nil, codex, trace))
	if v.Status != StatusClean || v.Reviewers[0].Model != "gpt-6.1-sol" || v.Reviewers[0].Effort != "high" {
		t.Fatalf("%+v", v)
	}
}
