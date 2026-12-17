package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

// widgetsHealthBody is a code health answer for Acme/widgets, with a field
// this version does not know.
const widgetsHealthBody = `{
	"repository": {"id": "` + widgetsID + `", "provider": "github", "fullName": "Acme/widgets"},
	"state": "watch",
	"bands": {"watchPct": 15.0, "refactorPct": 30.0},
	"baselineSnapshots": 14,
	"baselineSnapshotsNeeded": 14,
	"gatheringHistory": false,
	"latest": {"day": "2026-12-16", "commitSha": "38aee61baed4c0ffee", "coverage": {"measuredFiles": 176}},
	"metrics": [
		{"key": "changeReachPct", "latest": 10.6, "baseline": 10.0, "changePct": 6.0, "band": "ok"},
		{"key": "functionsOverThreshold", "latest": 234, "baseline": 200, "changePct": 17.0, "band": "watch"}
	],
	"hotspots": [
		{"path": "internal/report/report.go", "churn": 82, "dependents": 22, "functionsOverThreshold": 6, "complexityOverThreshold": 163, "score": 309304.0},
		{"path": "internal/cli/check.go", "churn": 93, "dependents": 1, "functionsOverThreshold": 12, "complexityOverThreshold": 381, "score": 71052.0}
	],
	"futureField": {"kept": true}
}`

// healthService answers whoami, the repository listing and widgets' health.
func healthService(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	paths := &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/whoami":
			_, _ = w.Write([]byte(whoamiBody))
		case "/v1/repositories":
			_, _ = w.Write([]byte(repositoriesBody(r.Header.Get("SlopCop-Workspace"))))
		case "/v1/repositories/" + widgetsID + "/health":
			_, _ = w.Write([]byte(widgetsHealthBody))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, paths
}

func TestHealthShowsTheRepositorysTrendAndHotspots(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, paths := healthService(t)
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "health", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{
		"Repository: Acme/widgets\n",
		"State:      watch: a metric is 15% or more above its baseline\n",
		"Measured:   2026-12-16, commit 38aee61baed4, 176 files\n",
		"Bands:      watch at 15% above the baseline, refactor at 30%\n",
		"functions over the complexity limit  234     200       +17%    watch\n",
		"1     internal/report/report.go  82                 22          6                     163\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if got := strings.Join(*paths, " "); got != "/v1/repositories /v1/repositories/"+widgetsID+"/health" {
		t.Errorf("paths = %s", got)
	}

	code, stdout, stderr = runCLI(t, "health", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("json exit = %d, stderr = %s", code, stderr)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("stdout is not json: %v\n%s", err, stdout)
	}
	// The service's answer is printed as it came, fields this version does
	// not know included.
	if decoded["state"] != "watch" || decoded["futureField"] == nil {
		t.Errorf("json = %v", decoded)
	}
}

func TestHealthUsesTheWorkspaceFlag(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	var workspaces []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workspaces = append(workspaces, r.Header.Get("SlopCop-Workspace"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/repositories":
			_, _ = w.Write([]byte(`{"repositories": [{"id": "` + widgetsID + `", "provider": "github", "fullName": "Acme/widgets", "enabled": true, "active": true}]}`))
		default:
			_, _ = w.Write([]byte(widgetsHealthBody))
		}
	}))
	t.Cleanup(server.Close)
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, _, stderr := runCLI(t, "health", "--root", repo, "--service", server.URL, "-w", teamID)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if len(workspaces) != 2 || workspaces[0] != teamID || workspaces[1] != teamID {
		t.Errorf("workspaces = %v", workspaces)
	}
}

func TestHealthOfARepositoryTheWorkspaceHasNotAdded(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, paths := healthService(t)
	repo := newRepo(t, "https://github.com/Acme/newthing.git")

	code, stdout, stderr := runCLI(t, "health", "--root", repo, "--service", server.URL)
	if code != 2 || stdout != "" {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	if !strings.Contains(stderr, "Acme/newthing is not in this workspace") {
		t.Errorf("stderr = %q", stderr)
	}
	for _, path := range *paths {
		if strings.HasSuffix(path, "/health") {
			t.Errorf("health was asked for: %v", *paths)
		}
	}
}

func TestTouchedHotspotsMatchesTheTopHotspotsTheChangeEdits(t *testing.T) {
	var hotspots []service.HealthHotspot
	for _, path := range []string{"a.go", "b.go", "simple.go", "d.go", "e.go", "f.go", "g.go", "h.go", "i.go", "j.go", "eleventh.go"} {
		hotspots = append(hotspots, service.HealthHotspot{Path: path, FunctionsOverThreshold: 1, ComplexityOverThreshold: 4})
	}
	// Nothing over the limit leaves nothing to simplify.
	hotspots[2].FunctionsOverThreshold, hotspots[2].ComplexityOverThreshold = 0, 0

	touched := touchedHotspots(hotspots, []string{"b.go", "simple.go", "eleventh.go", "other.go", "dir/a.go"})
	if len(touched) != 1 || touched[0].Path != "b.go" || touched[0].Rank != 2 {
		t.Errorf("touched = %+v", touched)
	}
	if touched := touchedHotspots(hotspots, nil); touched != nil {
		t.Errorf("no change touched %+v", touched)
	}
}

func TestHealthNoteIsGivenOnlyForABandOrATouchedHotspot(t *testing.T) {
	var health service.Health
	if err := json.Unmarshal([]byte(widgetsHealthBody), &health); err != nil {
		t.Fatal(err)
	}

	note := healthNote(health, []string{"internal/report/report.go", "README.md"})
	if note == nil || note.State != "watch" || note.Repository != "Acme/widgets" {
		t.Fatalf("note = %+v", note)
	}
	if len(note.Metrics) != 1 || note.Metrics[0].Key != "functionsOverThreshold" {
		t.Errorf("metrics = %+v", note.Metrics)
	}
	want := "You're editing internal/report/report.go, this repository's top refactor hotspot (6 functions over the limit). " +
		"This repository's code health is in its watch band (functions over the complexity limit +17% against its baseline). " +
		"Consider simplifying it, or propose a separate refactor."
	if note.Message != want {
		t.Errorf("message = %q\nwant      %q", note.Message, want)
	}

	// Within its baseline, a change that edits no hotspot gets no note.
	health.State = service.HealthOK
	if note := healthNote(health, []string{"README.md"}); note != nil {
		t.Errorf("ok note = %+v", note)
	}
	// Still building its baseline, a change that edits a hotspot gets one.
	health.State = service.HealthBaseline
	note = healthNote(health, []string{"internal/cli/check.go"})
	if note == nil || note.Message != "You're editing internal/cli/check.go, this repository's refactor hotspot #2 (12 functions over the limit). Consider simplifying it, or propose a separate refactor." {
		t.Errorf("baseline note = %+v", note)
	}
	note = healthNote(health, []string{"internal/cli/check.go", "internal/report/report.go"})
	if note == nil || !strings.HasPrefix(note.Message, "You're editing 2 of this repository's top refactor hotspots: internal/report/report.go (#1, 6 functions over the limit), internal/cli/check.go (#2, 12 functions over the limit). Consider simplifying them") {
		t.Errorf("two hotspots note = %+v", note)
	}
	// In the refactor band, a change anywhere gets one.
	health.State = service.HealthRefactor
	note = healthNote(health, nil)
	if note == nil || len(note.TouchedHotspots) != 0 || !strings.HasSuffix(note.Message, "`slopcop health` lists the files to start with.") {
		t.Errorf("refactor note = %+v", note)
	}
}

func TestHealthNoticePrintsOnceADayPerRepository(t *testing.T) {
	isolateUserConfig(t)
	note := &report.Health{Message: "You're editing a.go."}
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	var out strings.Builder

	printHealthNotice(&out, note, "https://github.com/Acme/widgets", now)
	printHealthNotice(&out, note, "https://github.com/Acme/widgets", now.Add(23*time.Hour))
	if out.String() != "slopcop: you're editing a.go.\n" {
		t.Fatalf("first day = %q", out.String())
	}
	// Another repository has a day of its own.
	out.Reset()
	printHealthNotice(&out, note, "https://github.com/Acme/gadgets", now.Add(time.Hour))
	if out.Len() == 0 {
		t.Error("another repository's line was held back")
	}
	out.Reset()
	printHealthNotice(&out, note, "https://github.com/Acme/widgets", now.Add(24*time.Hour))
	if out.Len() == 0 {
		t.Error("the next day's line was held back")
	}
	stamp, err := config.HealthNoticePath()
	if err != nil {
		t.Fatal(err)
	}
	// A record that cannot be read holds nothing back.
	if err := os.WriteFile(stamp, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !healthNoticeDue(stamp, "https://github.com/Acme/widgets", now) {
		t.Error("an unreadable record held the line back")
	}
	if !healthNoticeDue(filepath.Join(t.TempDir(), "missing"), "x", now) {
		t.Error("a missing record held the line back")
	}
}

// stubHealthCheck makes a check see Acme/widgets as an added repository
// with the given health answer.
func stubHealthCheck(t *testing.T, answer func() (service.Health, error)) *int {
	t.Helper()
	originalRepository, originalFetch := checkRepository, fetchHealth
	t.Cleanup(func() { checkRepository, fetchHealth = originalRepository, originalFetch })
	checkRepository = func(context.Context, *service.Client, string) (statusRepository, error) {
		return statusRepository{ID: widgetsID, State: statusActive, Enabled: true, Active: true}, nil
	}
	calls := new(int)
	fetchHealth = func(_ context.Context, _ *service.Client, id string) (service.Health, error) {
		*calls++
		if id != widgetsID {
			t.Errorf("health asked for %q", id)
		}
		return answer()
	}
	return calls
}

func cleanCheckService(t *testing.T, base string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": "clean",
			"baseCommit": "` + base + `",
			"applied": true,
			"summary": {"files": 1, "findings": 0, "incompletePolicies": 0, "failOn": "finding"},
			"findings": [],
			"incomplete": []
		}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func widgetsHealth(t *testing.T) service.Health {
	t.Helper()
	var health service.Health
	if err := json.Unmarshal([]byte(widgetsHealthBody), &health); err != nil {
		t.Fatal(err)
	}
	return health
}

func TestCheckReportsHealthWhenTheChangeEditsAHotspot(t *testing.T) {
	isolateUserConfig(t)
	health := widgetsHealth(t)
	health.State = service.HealthBaseline
	calls := stubHealthCheck(t, func() (service.Health, error) { return health, nil })
	repo := newRepo(t, "https://github.com/Acme/widgets.git")
	writeFile(t, repo, "internal/report/report.go", "package report\n")
	server := cleanCheckService(t, runGit(t, repo, "rev-parse", "HEAD"))

	code, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	var decoded struct {
		Status string         `json:"status"`
		Health *report.Health `json:"health"`
	}
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("stdout is not json: %v\n%s", err, stdout)
	}
	if decoded.Status != "clean" || decoded.Health == nil || decoded.Health.State != "baseline" ||
		len(decoded.Health.TouchedHotspots) != 1 || decoded.Health.TouchedHotspots[0].Path != "internal/report/report.go" ||
		decoded.Health.TouchedHotspots[0].Rank != 1 || decoded.Health.TouchedHotspots[0].FunctionsOverThreshold != 6 {
		t.Errorf("report = %+v, health = %+v", decoded, decoded.Health)
	}
	// JSON keeps stderr free of the line: the block says it.
	if strings.Contains(stderr, "refactor hotspot") {
		t.Errorf("json run printed the line: %q", stderr)
	}

	_, _, stderr = runCLI(t, "check", "--root", repo, "--service", server.URL)
	line := "slopcop: you're editing internal/report/report.go, this repository's top refactor hotspot (6 functions over the limit). Consider simplifying it, or propose a separate refactor.\n"
	if !strings.Contains(stderr, line) {
		t.Errorf("stderr lacks the line: %q", stderr)
	}
	_, _, stderr = runCLI(t, "check", "--root", repo, "--service", server.URL)
	if strings.Contains(stderr, "refactor hotspot") {
		t.Errorf("the line printed twice in a day: %q", stderr)
	}
	if *calls != 3 {
		t.Errorf("health asked %d times, want once a check", *calls)
	}
}

func TestCheckLeavesHealthOut(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     string
		answer  func(service.Health) (service.Health, error)
		asked   bool
		changed string
	}{
		{name: "within its baseline and no hotspot edited", changed: "README.md", asked: true,
			answer: func(h service.Health) (service.Health, error) { h.State = service.HealthOK; return h, nil }},
		{name: "the lookup failed", changed: "internal/report/report.go", asked: true,
			answer: func(service.Health) (service.Health, error) {
				return service.Health{}, errors.New("no healthy upstream")
			}},
		{name: "turned off", env: "1", changed: "internal/report/report.go",
			answer: func(h service.Health) (service.Health, error) { return h, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUserConfig(t)
			t.Setenv(healthNoticeDisableEnv, tc.env)
			health := widgetsHealth(t)
			calls := stubHealthCheck(t, func() (service.Health, error) { return tc.answer(health) })
			repo := newRepo(t, "https://github.com/Acme/widgets.git")
			writeFile(t, repo, tc.changed, "changed\n")
			server := cleanCheckService(t, runGit(t, repo, "rev-parse", "HEAD"))

			code, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
			if code != 0 {
				t.Fatalf("exit = %d, stderr = %s", code, stderr)
			}
			if strings.Contains(stdout, `"health"`) {
				t.Errorf("report has a health block: %s", stdout)
			}
			if asked := *calls > 0; asked != tc.asked {
				t.Errorf("asked = %v, want %v", asked, tc.asked)
			}
		})
	}
}

func TestCheckDoesNotWaitLongForHealth(t *testing.T) {
	isolateUserConfig(t)
	stubHealthCheck(t, func() (service.Health, error) { return service.Health{}, nil })
	originalFetch := fetchHealth
	// A lookup that never answers is dropped at the bound.
	fetchHealth = func(ctx context.Context, _ *service.Client, _ string) (service.Health, error) {
		<-ctx.Done()
		return service.Health{}, ctx.Err()
	}
	t.Cleanup(func() { fetchHealth = originalFetch })
	repo := newRepo(t, "https://github.com/Acme/widgets.git")
	writeFile(t, repo, "internal/report/report.go", "package report\n")
	server := cleanCheckService(t, runGit(t, repo, "rev-parse", "HEAD"))

	started := time.Now()
	code, stdout, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
	if code != 0 || strings.Contains(stdout, `"health"`) {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
	if waited := time.Since(started); waited > healthLookupTimeout+10*time.Second {
		t.Errorf("check took %s", waited)
	}
}

func TestHealthSaysWhatPutTheRepositoryInItsBand(t *testing.T) {
	var health service.Health
	if err := json.Unmarshal([]byte(widgetsHealthBody), &health); err != nil {
		t.Fatal(err)
	}
	floor := &service.HealthFloor{Band: "watch", ComplexityPerFile: 25.7, WatchAt: 20, RefactorAt: 40}
	refactorBand := "refactor"

	// The floor alone: no metric is in a band.
	absolute := health
	absolute.StateBasis = service.HealthBasisAbsolute
	absolute.Floor = floor
	absolute.Metrics = []service.HealthMetric{health.Metrics[0]}
	if got, want := healthStateText(absolute), "watch: 25.7 points of complexity over the limit per file, at or above the watch floor of 20"; got != want {
		t.Errorf("absolute state = %q\nwant            %q", got, want)
	}
	var out strings.Builder
	writeHealth(&out, absolute)
	if want := "Floor:      25.7 points of complexity over the limit per file; watch at 20, refactor at 40, whatever the baseline\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
	note := healthNote(absolute, nil)
	if note == nil || note.StateBasis != "absolute" || note.Floor == nil || !strings.Contains(note.Message,
		"in its watch band (25.7 points of complexity over the limit per file, at or above the watch floor of 20).") {
		t.Errorf("absolute note = %+v", note)
	}

	// Both: a metric past its band and the floor.
	both := health
	both.State = service.HealthRefactor
	both.StateBasis = service.HealthBasisBoth
	both.Floor = &service.HealthFloor{Band: "refactor", ComplexityPerFile: 41, WatchAt: 20, RefactorAt: 40}
	both.Metrics = []service.HealthMetric{health.Metrics[0], {Key: "functionsOverThreshold", Latest: health.Metrics[1].Latest, Baseline: health.Metrics[1].Baseline, ChangePct: health.Metrics[1].ChangePct, Band: &refactorBand}}
	if got, want := healthStateText(both), "refactor: a metric is 30% or more above its baseline, and 41 points of complexity over the limit per file, at or above the refactor floor of 40; consider a refactor"; got != want {
		t.Errorf("both state = %q\nwant        %q", got, want)
	}
	// Both, with each half in a different band: the metric reached watch
	// and the floor refactor, so neither half claims the state's band.
	mixed := health
	mixed.State = service.HealthRefactor
	mixed.StateBasis = service.HealthBasisBoth
	mixed.Floor = &service.HealthFloor{Band: "refactor", ComplexityPerFile: 41, WatchAt: 20, RefactorAt: 40}
	if got, want := healthStateText(mixed), "refactor: a metric is 15% or more above its baseline, and 41 points of complexity over the limit per file, at or above the refactor floor of 40; consider a refactor"; got != want {
		t.Errorf("mixed state = %q\nwant         %q", got, want)
	}
	// The baseline gave refactor and the floor only watch.
	mixed.Metrics = []service.HealthMetric{{Key: "functionsOverThreshold", Band: &refactorBand}}
	mixed.Floor = &service.HealthFloor{Band: "watch", ComplexityPerFile: 25, WatchAt: 20, RefactorAt: 40}
	if got, want := healthStateText(mixed), "refactor: a metric is 30% or more above its baseline, and 25 points of complexity over the limit per file, at or above the watch floor of 20; consider a refactor"; got != want {
		t.Errorf("mixed state = %q\nwant         %q", got, want)
	}
	if note := healthNote(mixed, nil); note == nil || !strings.Contains(note.Message, "at or above the watch floor of 20") {
		t.Errorf("mixed note = %+v", note)
	}

	note = healthNote(both, nil)
	if note == nil || !strings.Contains(note.Message, "(functions over the complexity limit +17% against its baseline; 41 points of complexity over the limit per file, at or above the refactor floor of 40)") {
		t.Errorf("both note = %+v", note)
	}

	// A service that sends no basis judged by the baseline alone, and there
	// is no Floor line.
	out.Reset()
	writeHealth(&out, health)
	if strings.Contains(out.String(), "Floor:") || healthStateText(health) != "watch: a metric is 15% or more above its baseline" {
		t.Errorf("relative output:\n%s", out.String())
	}
}
