package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
	"github.com/BrokkAi/slopcop/internal/update"
)

// futureKeyConfig is a config with a [review] key this slopcop does not
// read, as one written for a newer slopcop has.
const futureKeyConfig = "[check]\nexclude = [\"docs/**\"]\n\n[review]\nfuture_key = [\"docs/**\"]\n"

// fakeReleases stands in for the release server and the running binary of a
// check the repository's config stopped.
type fakeReleases struct {
	executable string
	latest     string
	lookupErr  error
	applyErr   error
	// lookups counts the questions asked, and deadline is how long the last
	// one was given.
	lookups  int
	deadline time.Duration
	// applied is the release and the binary each update was for.
	applied [][2]string
}

func (f *fakeReleases) install(t *testing.T) {
	t.Helper()
	previous := checkReleases
	checkReleases = func() updateSource {
		return updateSource{
			executable: f.executable,
			latest: func(ctx context.Context) (string, error) {
				f.lookups++
				if deadline, ok := ctx.Deadline(); ok {
					f.deadline = time.Until(deadline)
				}
				return f.latest, f.lookupErr
			},
			apply: func(_ context.Context, tag, executable string) error {
				f.applied = append(f.applied, [2]string{tag, executable})
				return f.applyErr
			},
		}
	}
	t.Cleanup(func() { checkReleases = previous })
}

// configFailure is the JSON report of a failed check.
type configFailure struct {
	Status    string `json:"status"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Remedy    string `json:"remedy"`
	Retryable bool   `json:"retryable"`
}

// futureKeyCheck runs a check that reviews, as version, in a repository
// whose config has a key this slopcop does not read. The check must stop
// before anything is sent or reviewed. env is set over an environment in
// which a release build looks for a newer release and replaces itself.
func futureKeyCheck(t *testing.T, version string, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	repo, base := scopesRepo(t, futureKeyConfig)
	// After scopesRepo, which isolates the environment and clears CI.
	updatesOn(t)
	for name, value := range env {
		t.Setenv(name, value)
	}
	writeFile(t, repo, "main.go", "package main\n")
	fakeReviewer(t, "both", "codex-capture-prompt", "")
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	var out, errOut bytes.Buffer
	code = execute(context.Background(), append([]string{"check", "--root", repo, "--base", base, "--service", server.URL}, args...), version, &out, &errOut)
	if sent.Load() != 0 {
		t.Errorf("%d request(s) reached the service from a check its config stopped", sent.Load())
	}
	return code, out.String(), errOut.String()
}

// updatesOn clears what keeps a release build from looking for a newer
// release or replacing itself, which the environment of a CI job sets.
func updatesOn(t *testing.T) {
	t.Helper()
	t.Setenv(update.DisableEnv, "")
	t.Setenv(update.AutoDisableEnv, "")
	t.Setenv("CI", "")
}

func TestUnknownConfigKeyLooksForANewerRelease(t *testing.T) {
	const unknownKey = `.slopcop/config.toml: [review] has unknown key "future_key"; its keys are non_code and include`
	const asBefore = unknownKey + ". If a newer slopcop added the key, update slopcop."
	selfManaged := func(t *testing.T) string { return filepath.Join(t.TempDir(), "slopcop") }
	packaged := func(t *testing.T) string {
		binary, _ := globalNpmInstall(t)
		return binary
	}
	for _, tc := range []struct {
		name       string
		version    string
		executable func(t *testing.T) string
		releases   fakeReleases
		env        map[string]string
		// What the failure must be.
		code          string
		retryable     bool
		lookups       int
		applied       bool
		message       []string
		remedy        string
		stderrUpdates bool
	}{
		{
			name: "a newer release replaces a self-managed binary", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"},
			code:     configNeedsNewerCode, retryable: true, lookups: 1, applied: true, stderrUpdates: true,
			message: []string{unknownKey, "slopcop updated itself from v0.0.27 to it"},
			remedy:  "Run the same command again; it runs v0.0.28.",
		},
		{
			name: "a newer release names a packaged binary's upgrade command", version: "v0.0.27", executable: packaged,
			releases: fakeReleases{latest: "v0.0.28"},
			code:     configNeedsNewerCode, lookups: 1,
			message: []string{unknownKey, "slopcop v0.0.28 is out (you have v0.0.27) and may have added the key."},
			remedy:  "Upgrade, then run the same command again: npm install --global @brokkai/slopcop@latest",
		},
		{
			name: "automatic updates turned off", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"}, env: map[string]string{update.AutoDisableEnv: "1"},
			code: configNeedsNewerCode, lookups: 1,
			message: []string{unknownKey, "slopcop v0.0.28 is out (you have v0.0.27)"},
			remedy:  "Upgrade, then run the same command again: slopcop update",
		},
		{
			name: "a CI job keeps the version it installed", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"}, env: map[string]string{"CI": "true"},
			code: configNeedsNewerCode, lookups: 1,
			remedy: "Upgrade, then run the same command again: slopcop update",
		},
		{
			name: "an update that fails names the command", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28", applyErr: errors.New("checksum mismatch")},
			code:     configNeedsNewerCode, lookups: 1, applied: true, stderrUpdates: true,
			message: []string{unknownKey, "Updating to it failed: checksum mismatch."},
			remedy:  "Upgrade, then run the same command again: slopcop update",
		},
		{
			name: "a pre-release is named but not installed", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.1.0-rc1"},
			code:     configNeedsNewerCode, lookups: 1,
			remedy: "Upgrade, then run the same command again: slopcop update",
		},
		{
			name: "no newer release makes the key a typo", version: "v0.0.28", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"},
			code:     configUnknownKeyCode, lookups: 1,
			message: []string{unknownKey, "No release is newer than this slopcop (v0.0.28), so none added the key: it is misspelled."},
			remedy:  "Correct or remove the key, then run the same command again.",
		},
		{
			name: "a lookup that fails", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{lookupErr: errors.New("no route to host")},
			code:     configUnknownKeyCode, lookups: 1,
			message: []string{asBefore},
			remedy:  "slopcop could not tell whether a newer release is out (no route to host); `slopcop update --check` asks again. If the key is misspelled, correct it.",
		},
		{
			name: "notices turned off", version: "v0.0.27", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"}, env: map[string]string{update.DisableEnv: "1"},
			code:    configUnknownKeyCode,
			message: []string{asBefore},
			remedy:  "slopcop did not look for a newer release, since $SLOPCOP_NO_UPDATE_NOTICE is set; `slopcop update --check` looks. If the key is misspelled, correct it.",
		},
		{
			name: "a dev build", version: "v0.0.27-3-gabc123", executable: selfManaged,
			releases: fakeReleases{latest: "v0.0.28"},
			code:     configUnknownKeyCode,
			message:  []string{asBefore},
			remedy:   "slopcop did not look for a newer release, since this build (v0.0.27-3-gabc123) is not a release. If the key is misspelled, correct it.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			releases := tc.releases
			releases.executable = tc.executable(t)
			releases.install(t)
			code, stdout, stderr := futureKeyCheck(t, tc.version, tc.env, "--format", "json")
			if code != service.ExitIncomplete {
				t.Fatalf("exit %d; want %d\n%s\n%s", code, service.ExitIncomplete, stdout, stderr)
			}
			var failure configFailure
			if err := json.Unmarshal([]byte(stdout), &failure); err != nil {
				t.Fatalf("stdout is not JSON: %v: %s", err, stdout)
			}
			if failure.Status != "failed" || failure.Code != tc.code || failure.Retryable != tc.retryable {
				t.Errorf("failure = %+v; want code %s, retryable %v", failure, tc.code, tc.retryable)
			}
			for _, want := range tc.message {
				if !strings.Contains(failure.Message, want) {
					t.Errorf("message = %q; want it to hold %q", failure.Message, want)
				}
			}
			if failure.Remedy != tc.remedy {
				t.Errorf("remedy = %q; want %q", failure.Remedy, tc.remedy)
			}
			if releases.lookups != tc.lookups {
				t.Errorf("%d lookup(s); want %d", releases.lookups, tc.lookups)
			}
			if tc.lookups > 0 && (releases.deadline <= 0 || releases.deadline > releaseLookupWait) {
				t.Errorf("the lookup was given %s; want at most %s", releases.deadline, releaseLookupWait)
			}
			if applied := len(releases.applied) > 0; applied != tc.applied {
				t.Errorf("applied = %v; want %v", releases.applied, tc.applied)
			}
			if tc.applied && releases.applied[0] != [2]string{tc.releases.latest, releases.executable} {
				t.Errorf("applied %q; want %s to %s", releases.applied, tc.releases.latest, releases.executable)
			}
			if updating := strings.Contains(stderr, "updating from "+tc.version+" to "+tc.releases.latest+"..."); updating != tc.stderrUpdates {
				t.Errorf("stderr says updating = %v; want %v\n%s", updating, tc.stderrUpdates, stderr)
			}
			if !strings.Contains(stderr, "slopcop: "+tc.code+": "+unknownKey) {
				t.Errorf("stderr does not lead with the code and the key:\n%s", stderr)
			}
		})
	}
}

// The human report of the same failure: nothing on stdout, and stderr leads
// with the code, as every coded failure does.
func TestUnknownConfigKeyInTheHumanFormat(t *testing.T) {
	releases := fakeReleases{latest: "v0.0.28"}
	releases.executable, _ = globalNpmInstall(t)
	releases.install(t)
	code, stdout, stderr := futureKeyCheck(t, "v0.0.27", nil)
	want := "slopcop: config_needs_newer_slopcop: .slopcop/config.toml: [review] has unknown key \"future_key\"; its keys are non_code and include. " +
		"slopcop v0.0.28 is out (you have v0.0.27) and may have added the key.\n" +
		"Upgrade, then run the same command again: npm install --global @brokkai/slopcop@latest\n"
	if code != service.ExitIncomplete || stdout != "" || !strings.HasSuffix(stderr, want) {
		t.Errorf("exit %d, stdout %q, stderr:\n%s\nwant it to end:\n%s", code, stdout, stderr, want)
	}
}

// A check that reviews nothing leaves a [review] table it cannot read alone,
// so it has no reason to ask the release server anything.
func TestStaticOnlyCheckAsksNoReleaseServerAboutAnUnknownKey(t *testing.T) {
	repo, base := scopesRepo(t, futureKeyConfig)
	updatesOn(t)
	writeFile(t, repo, "main.go", "package main\n")
	releases := fakeReleases{latest: "v0.0.28", executable: filepath.Join(t.TempDir(), "slopcop")}
	releases.install(t)
	server, patches := patchService(t, base)
	var out, errOut bytes.Buffer
	code := execute(context.Background(), []string{"check", "--root", repo, "--base", base, "--mode", "static", "--service", server.URL, "--format", "json"}, "v0.0.27", &out, &errOut)
	if code != 0 || len(patches()) != 1 || releases.lookups != 0 || len(releases.applied) != 0 {
		t.Errorf("exit %d, %d check(s) sent, %d lookup(s), applied %q\n%s\n%s", code, len(patches()), releases.lookups, releases.applied, out.String(), errOut.String())
	}
}
