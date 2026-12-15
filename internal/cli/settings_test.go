package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
)

func TestResolveMode(t *testing.T) {
	reviewers := &config.Review{Reviewers: []string{"terra", "sol"}}
	noEnv := func(string) string { return "" }
	ci := func(name string) string {
		if name == "CI" {
			return "true"
		}
		return ""
	}
	for _, tc := range []struct {
		name, flag     string
		static, ai     bool
		cfg            config.Config
		getenv         func(string) string
		want, fallback string
		bad            bool
	}{
		{"default with reviewers", "", false, false, config.Config{Review: reviewers}, noEnv, modeBoth, "", false},
		{"default without reviewers", "", false, false, config.Config{}, noEnv, modeStatic, staticForNoReviewers, false},
		{"default in CI", "", false, false, config.Config{Review: reviewers}, ci, modeStatic, staticForCI, false},
		{"config both in CI", "", false, false, config.Config{Mode: modeBoth}, ci, modeBoth, "", false},
		{"flag both without reviewers", modeBoth, false, false, config.Config{}, noEnv, modeBoth, "", false},
		{"ai flag in CI", "", false, true, config.Config{}, ci, modeAI, "", false},
		{"config", "", false, false, config.Config{Mode: modeAI}, noEnv, modeAI, "", false},
		{"flag wins", modeStatic, false, false, config.Config{Mode: modeAI}, noEnv, modeStatic, "", false},
		{"unknown config", "", false, false, config.Config{Mode: "bad"}, noEnv, "", "", true},
		{"conflict", "", true, true, config.Config{}, noEnv, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, fallback, err := resolveMode(tc.flag, tc.static, tc.ai, tc.cfg, tc.getenv)
			if (err != nil) != tc.bad || got != tc.want || fallback != tc.fallback {
				t.Fatalf("got %q (%q), %v", got, fallback, err)
			}
		})
	}
}

func TestInCI(t *testing.T) {
	for env, want := range map[string]bool{
		"":                     false,
		"CI=false":             false,
		"CI=0":                 false,
		"CI=true":              true,
		"CI=1":                 true,
		"TF_BUILD=True":        true,
		"JENKINS_URL=http://j": true,
	} {
		name, value, _ := strings.Cut(env, "=")
		getenv := func(key string) string {
			if key == name {
				return value
			}
			return ""
		}
		if got := inCI(getenv); got != want {
			t.Errorf("%q: got %v", env, got)
		}
	}
}

func TestReviewSettingsValidation(t *testing.T) {
	got, err := reviewSettings(config.Config{}, 0)
	if err != nil || len(got.Reviewers) != 0 || got.Timeout != review.DefaultTimeout {
		t.Fatalf("defaults = %+v, %v", got, err)
	}
	for _, cfg := range []config.Config{{Review: &config.Review{Reviewers: []string{"terra", "sol", "flash", "haiku", "terra"}}}, {Review: &config.Review{Timeout: "0s"}}, {Review: &config.Review{Adapters: map[string]config.Adapter{"bad": {Command: []string{"x"}}}}}, {Review: &config.Review{Reviewers: []string{"terra", "sol"}, MinCompleted: 3}}, {Review: &config.Review{MinCompleted: -1}}, {Review: &config.Review{Provider: "pi"}}} {
		if _, err := reviewSettings(cfg, 0); err == nil || !strings.Contains(err.Error(), "config") {
			t.Errorf("expected config validation error; got %v", err)
		}
	}
	got, err = reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"terra"}, Timeout: "3s", Adapters: map[string]config.Adapter{"codex": {Command: []string{"runner"}}}}}, 5*time.Second)
	if err != nil || got.Timeout != 5*time.Second || got.Adapters["codex"][0] != "runner" {
		t.Fatalf("override = %+v, %v", got, err)
	}
	got, err = reviewSettings(config.Config{Review: &config.Review{Provider: "copilot", Adapters: map[string]config.Adapter{"copilot": {Command: []string{"copilot", "--acp"}}}}}, 0)
	if err != nil || got.Provider != review.ProviderCopilot || got.Adapters["copilot"][0] != "copilot" {
		t.Fatalf("copilot = %+v, %v", got, err)
	}
	got, err = reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"terra", "sol"}, MinCompleted: 2}}, 0)
	if err != nil || got.MinCompleted != 2 {
		t.Fatalf("minCompleted = %+v, %v", got, err)
	}
	if got.SecondPass {
		t.Fatalf("the second pass is on without its setting: %+v", got)
	}
	got, err = reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"terra"}, SecondPass: true}}, 0)
	if err != nil || !got.SecondPass {
		t.Fatalf("secondPass = %+v, %v", got, err)
	}
}

func TestReviewSettingsChatModels(t *testing.T) {
	for name, r := range map[string]*config.Review{
		"no model":             {Reviewers: []string{"openrouter"}},
		"no model as fallback": {Reviewers: []string{"terra"}, Fallbacks: []string{"openrouter"}},
		"router":               {Reviewers: []string{"openrouter"}, Models: map[string]string{"openrouter": "openrouter/auto"}},
		"web search variant":   {Reviewers: []string{"openrouter"}, Models: map[string]string{"openrouter": "vendor/model:online"}},
		"family without one":   {Reviewers: []string{"terra"}, Models: map[string]string{"terra": "vendor/model"}},
	} {
		if _, err := reviewSettings(config.Config{Review: r}, 0); err == nil || !strings.Contains(err.Error(), "review.models") {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"terra", "openrouter"}, Models: map[string]string{"openrouter": "vendor/model:nitro"}}}, 0)
	if err != nil || got.Models[review.OpenRouter] != "vendor/model:nitro" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"ollama"}, Models: map[string]string{"ollama": "bad name"}}}, 0); err == nil || !strings.Contains(err.Error(), "review.models") {
		t.Fatalf("accepted a bad Ollama model: %v", err)
	}
	got, err = reviewSettings(config.Config{Review: &config.Review{Reviewers: []string{"ollama"}, Models: map[string]string{"ollama": "qwen3-coder:30b"}}}, 0)
	if err != nil || got.Models[review.Ollama] != "qwen3-coder:30b" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestConfigSetsAndUnsetsTheChatModel(t *testing.T) {
	var cfg config.Config
	if err := setConfigValue(&cfg, "review.models.openrouter", "vendor/model:online"); err == nil {
		t.Fatal("accepted a web search variant")
	}
	if err := setConfigValue(&cfg, "review.models.terra", "vendor/model"); err == nil {
		t.Fatal("pinned terra to a model of no family")
	}
	if err := setConfigValue(&cfg, "review.models.openrouter", "vendor/model"); err != nil {
		t.Fatal(err)
	}
	if got, err := configValue(cfg, "review.models.openrouter"); err != nil || got != "vendor/model" {
		t.Fatalf("%q %v", got, err)
	}
	if err := unsetConfigValue(&cfg, "review.models.openrouter"); err != nil {
		t.Fatal(err)
	}
	if cfg.Review != nil {
		t.Fatalf("empty review section kept: %+v", cfg.Review)
	}
	if got, err := configValue(cfg, "review.models.openrouter"); err != nil || got != "(not set)" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestConfigPinsAReviewerModel(t *testing.T) {
	var cfg config.Config
	if err := setConfigValue(&cfg, "review.models.sol", "gpt-6.1-terra"); err == nil || !strings.Contains(err.Error(), "not a sol model") {
		t.Fatalf("pinned sol to a terra model: %v", err)
	}
	if err := setConfigValue(&cfg, "review.models.nope", "gpt-5.6-sol"); err == nil {
		t.Fatal("accepted an unknown family")
	}
	if err := setConfigValue(&cfg, "review.models.sol", "gpt-5.6-sol"); err != nil {
		t.Fatal(err)
	}
	cfg.Review.Reviewers = []string{"sol"}
	got, err := reviewSettings(cfg, 0)
	if err != nil || got.Models[review.Sol] != "gpt-5.6-sol" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := unsetConfigValue(&cfg, "review.models.sol"); err != nil {
		t.Fatal(err)
	}
	if got, err := configValue(cfg, "review.models.sol"); err != nil || got != "(not set)" {
		t.Fatalf("%q %v", got, err)
	}
}

// TestCheckWithNoModeAndNoReviewersRunsStatic covers a machine or CI job that
// never ran slopcop init: a check with no mode set runs only the static half,
// keeps its exit code, and outside CI says once why the review did not run.
func TestCheckWithNoModeAndNoReviewersRunsStatic(t *testing.T) {
	for _, ci := range []string{"", "true"} {
		t.Run("CI="+ci, func(t *testing.T) {
			isolateUserConfig(t)
			// isolateUserConfig pins mode static; this test needs it unset.
			if _, err := config.Save(config.Config{}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CI", ci)
			repo := newRepo(t, "https://github.com/BrokkAi/slopcop.git")
			base := runGit(t, repo, "rev-parse", "HEAD")
			if err := os.WriteFile(filepath.Join(repo, "added.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status": "clean", "baseCommit": "` + base + `", "applied": true,
					"summary": {"files": 1, "findings": 0, "incompletePolicies": 0, "failOn": "finding"},
					"findings": [], "incomplete": []}`))
			}))
			defer server.Close()
			code, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
			if code != 0 {
				t.Fatalf("exit = %d, stderr = %s", code, stderr)
			}
			var report map[string]any
			if err := json.Unmarshal([]byte(stdout), &report); err != nil {
				t.Fatalf("stdout is not json: %v\n%s", err, stdout)
			}
			if report["status"] != "clean" || report["review"] != nil {
				t.Fatalf("report = %v", report)
			}
			if notice := strings.Contains(stderr, "no reviewers are configured"); notice != (ci == "") {
				t.Fatalf("notice printed = %v with CI=%q: %s", notice, ci, stderr)
			}
			if strings.Contains(stderr, "reviewing with") {
				t.Fatalf("a review ran: %s", stderr)
			}
		})
	}
}

func TestReviewSkippedReasonNamesTheFallback(t *testing.T) {
	for fallback, want := range map[string]string{
		staticForCI:          report.ReviewSkippedCI,
		staticForNoReviewers: report.ReviewSkippedNoReviewers,
		"":                   report.ReviewSkippedStaticMode,
	} {
		if got := reviewSkippedReason(fallback); got != want {
			t.Errorf("reviewSkippedReason(%q) = %q, want %q", fallback, got, want)
		}
	}
}

// TestConfigPricesAndBilling covers the settings that say what a review
// costs: a price by model, family or adapter, and how an adapter's login pays.
func TestConfigPricesAndBilling(t *testing.T) {
	var cfg config.Config
	for key, value := range map[string]string{
		"review.prices.sonnet":    "input=two",
		"review.prices.":          "input=1",
		"review.billing.claude":   "free",
		"review.billing.sonnet":   "metered",
		"review.prices.my model":  "input=1",
		"review.prices.gpt-6-sol": "inputs=1",
	} {
		if err := setConfigValue(&cfg, key, value); err == nil {
			t.Fatalf("accepted %s=%s", key, value)
		}
	}
	// The built-in prices are the daily sync's to change, so they are read
	// from the table. A family's first entry is its newest model's.
	list := review.ListPrices()
	sonnet := list[slices.IndexFunc(list, func(l review.ListedPrice) bool { return l.Family == review.Sonnet })]
	if got, err := configValue(cfg, "review.prices.sonnet"); err != nil || got != sonnet.Price.String()+" (not set; the list price of "+sonnet.Name()+" on "+review.ListPricesDate+")" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := configValue(cfg, "review.prices.grok"); err != nil || got != "(not set)" {
		t.Fatalf("%q %v", got, err)
	}
	// A model id holds dots and slashes.
	for key, value := range map[string]string{"review.prices.sonnet": "input=3,output=15", "review.prices.vendor/model-1.5": "input=0.5,cachedRead=0.05,output=2", "review.prices.copilot": "request=0.04", "review.billing.claude": "subscription"} {
		if err := setConfigValue(&cfg, key, value); err != nil {
			t.Fatal(err)
		}
		want := value
		if got, err := configValue(cfg, key); err != nil || got != want {
			t.Fatalf("%s: %q %v", key, got, err)
		}
	}
	table, err := configValue(cfg, "review.prices")
	if err != nil || !strings.Contains(table, "sonnet input=3,output=15 (set)\n") || !strings.Contains(table, "copilot request=0.04 (set)\n") {
		t.Fatalf("%q %v", table, err)
	}
	// Every generation's list price is there, but for the family with a
	// price set, which covers each of its models.
	for _, l := range list {
		line := l.Name() + " " + l.Price.String() + " (list price on " + review.ListPricesDate + ")"
		if got := strings.Contains(table+"\n", line+"\n"); got == (l.Family == review.Sonnet) {
			t.Fatalf("%q in the table: %v\n%s", line, got, table)
		}
	}
	settings, err := reviewSettings(cfg, 0)
	if err != nil || settings.Prices["sonnet"].Output != 15 || *settings.Prices["vendor/model-1.5"].CachedRead != 0.05 || settings.Prices["copilot"].Request != 0.04 || settings.Billing["claude"] != review.BillingSubscription {
		t.Fatalf("%+v %v", settings, err)
	}
	if got, err := configValue(cfg, "review.billing.copilot"); err != nil || got != "subscription (not set)" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := configValue(cfg, "review.billing.codex"); err != nil || !strings.HasPrefix(got, "(not set") {
		t.Fatalf("%q %v", got, err)
	}
	for _, key := range []string{"review.prices.sonnet", "review.prices.vendor/model-1.5", "review.prices.copilot", "review.billing.claude"} {
		if err := unsetConfigValue(&cfg, key); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.Review != nil {
		t.Fatalf("empty review section kept: %+v", cfg.Review)
	}
	// A hand-edited config is checked when a review reads it.
	negative := -1.0
	if _, err := reviewSettings(config.Config{Review: &config.Review{Prices: map[string]config.Price{"sonnet": {CachedRead: &negative}}}}, 0); err == nil || !strings.Contains(err.Error(), "review.prices.sonnet") {
		t.Fatal(err)
	}
	if _, err := reviewSettings(config.Config{Review: &config.Review{Billing: map[string]string{"claude": "free"}}}, 0); err == nil || !strings.Contains(err.Error(), "review.billing.claude") {
		t.Fatal(err)
	}
	if _, err := reviewSettings(config.Config{Review: &config.Review{Billing: map[string]string{"sonnet": "metered"}}}, 0); err == nil || !strings.Contains(err.Error(), "review.billing.sonnet") {
		t.Fatal(err)
	}
}
