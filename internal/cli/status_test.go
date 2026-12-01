package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusShowsAnActiveRepository(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, calls := accountService(t, nil)
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	want := "Repository: Acme/widgets (github)\n" +
		"State:      active\n" +
		"Account:    dave <dave@example.com>\n" +
		"Workspace:  Dave (personal, owner)\n" +
		"Chosen by:  this login's workspace (`slopcop workspace use`)\n" +
		"Also in:    \"Acme team\" (active)\n" +
		"PR checks:  " + pullRequestChecksText + "\n" +
		"Plan:       Free\n" +
		"Service:    " + server.URL + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	// The account's other workspace is asked for the repository too.
	if len(*calls) != 3 || (*calls)[0].path != "/v1/whoami" || (*calls)[1].path != "/v1/repositories" ||
		(*calls)[2].path != "/v1/repositories" || (*calls)[2].workspace != teamID {
		t.Errorf("calls = %+v", *calls)
	}

	code, stdout, _ = runCLI(t, "status", "--root", repo, "--format", "json", "--service", server.URL)
	if code != 0 {
		t.Fatalf("json exit = %d", code)
	}
	var decoded struct {
		Service    string `json:"service"`
		Plan       string `json:"plan"`
		Repository struct {
			URL      string `json:"url"`
			FullName string `json:"fullName"`
			Provider string `json:"provider"`
			State    string `json:"state"`
			ID       string `json:"id"`
			Enabled  bool   `json:"enabled"`
			Active   bool   `json:"active"`
		} `json:"repository"`
	}
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("stdout is not json: %v\n%s", err, stdout)
	}
	if decoded.Service != server.URL || decoded.Plan != "free" {
		t.Errorf("json = %+v", decoded)
	}
	if decoded.Repository.URL != "https://github.com/Acme/widgets" ||
		decoded.Repository.FullName != "Acme/widgets" ||
		decoded.Repository.Provider != "github" ||
		decoded.Repository.State != statusActive ||
		decoded.Repository.ID != widgetsID ||
		!decoded.Repository.Enabled || !decoded.Repository.Active {
		t.Errorf("repository = %+v", decoded.Repository)
	}
}

func TestStatusShowsADisabledRepository(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, _ := accountService(t, nil)
	repo := newRepo(t, "https://github.com/Acme/gadgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "State:      disabled\n") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestStatusShowsAnEnabledRepositoryOverTheLimit(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/whoami":
			_, _ = w.Write([]byte(whoamiBody))
		case "/v1/repositories":
			_, _ = w.Write([]byte(`{"repositories": [
				{"id": "` + gadgetsID + `", "provider": "github", "fullName": "Acme/gadgets", "enabled": true, "active": false}
			]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	repo := newRepo(t, "https://github.com/Acme/gadgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "State:      enabled, over the limit\n") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestStatusShowsARepositoryThatIsNotAdded(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, _ := accountService(t, nil)
	repo := newRepo(t, "https://github.com/Acme/newthing.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "State:      not added (the next check adds it)\n") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestStatusShowsAnUnsupportedHost(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, calls := accountService(t, nil)
	repo := newRepo(t, "https://example.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "Repository: Acme/widgets\n") {
		t.Errorf("stdout = %q", stdout)
	}
	if !strings.Contains(stdout, "SlopCop checks github.com, gitlab.com and bitbucket.org") {
		t.Errorf("stdout = %q", stdout)
	}
	if len(*calls) != 1 || (*calls)[0].path != "/v1/whoami" {
		t.Errorf("status listed repositories for an unsupported host: %+v", *calls)
	}
}

func TestStatusUsesTheWorkspaceFlag(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, calls := accountService(t, nil)
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "-w", "Acme team", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "Workspace:  Acme team (team, member)\n") {
		t.Errorf("stdout = %q", stdout)
	}
	// The workspace named is listed, then the account's other one.
	if len(*calls) != 3 || (*calls)[1].path != "/v1/repositories" || (*calls)[1].workspace != teamID ||
		(*calls)[2].workspace != personalID {
		t.Errorf("calls = %+v", *calls)
	}
}

func TestStatusNeedsAnOrigin(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, "")

	code, _, stderr := runCLI(t, "status", "--root", repo, "--service", "https://example.invalid")
	if code != 2 || !strings.Contains(stderr, "no origin remote") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
}

func TestStatusPrintsTheServiceRemedy(t *testing.T) {
	isolateUserConfig(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code": "auth_required", "message": "Sign in to check a change.", "remedy": "Approve this login in the browser.", "retryable": false}`))
	}))
	t.Cleanup(server.Close)
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stdout, "Login:      not signed in\n") ||
		!strings.Contains(stdout, "Remote:     unavailable (auth_required): Sign in to check a change.\n") {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	for _, want := range []string{"Sign in to check a change.", "Approve this login in the browser.", "Sign in with `slopcop login`."} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

// rateLimitedService answers every request rate_limited, asking for a
// wait of retryAfter.
func rateLimitedService(t *testing.T, retryAfter string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", retryAfter)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests.","remedy":"Wait and retry.","retryable":true}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// TestStatusPrintsItsLocalHalfWhenRateLimited covers BrokkAi/slopcop#284:
// a rate limit is when the service, login and workspace matter most, so
// status still says what it knows without the service.
func TestStatusPrintsItsLocalHalfWhenRateLimited(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server := rateLimitedService(t, "900")
	repo := newRepo(t, "https://github.com/Acme/widgets.git")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL, "--workspace", "Experimental")
	if code != 2 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	want := "Repository: Acme/widgets (github)\n" +
		"State:      unknown (the service did not answer)\n" +
		"Workspace:  \"Experimental\"\n" +
		"Chosen by:  --workspace\n" +
		"Login:      signed in\n" +
		"Service:    " + server.URL + "\n" +
		"Remote:     unavailable (rate_limited): Too many requests.\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if !strings.Contains(stderr, "The service asks to wait about 15 minutes before trying again.") {
		t.Errorf("stderr = %q", stderr)
	}

	code, stdout, _ = runCLI(t, "status", "--root", repo, "--service", server.URL, "--format", "json")
	var decoded struct {
		Service    string `json:"service"`
		SignedIn   bool   `json:"signedIn"`
		Source     string `json:"workspaceSource"`
		Repository struct {
			FullName string `json:"fullName"`
			State    string `json:"state"`
		} `json:"repository"`
		Unavailable struct {
			Code              string `json:"code"`
			Retryable         bool   `json:"retryable"`
			RetryAfterSeconds int    `json:"retryAfterSeconds"`
		} `json:"unavailable"`
	}
	if code != 2 || json.Unmarshal([]byte(stdout), &decoded) != nil {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	if decoded.Service != server.URL || !decoded.SignedIn || decoded.Source != sourceLogin ||
		decoded.Repository.FullName != "Acme/widgets" || decoded.Repository.State != statusUnknown ||
		decoded.Unavailable.Code != "rate_limited" || !decoded.Unavailable.Retryable || decoded.Unavailable.RetryAfterSeconds != 900 {
		t.Errorf("json = %+v", decoded)
	}
}

func TestWhoamiPrintsItsLocalHalfWhenRateLimited(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server := rateLimitedService(t, "30")

	code, stdout, stderr := runCLI(t, "whoami", "--service", server.URL)
	if code != 2 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	want := "Login:     signed in\n" +
		"Service:   " + server.URL + "\n" +
		"Remote:    unavailable (rate_limited): Too many requests.\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if !strings.Contains(stderr, "The service asks to wait 30 seconds before trying again.") {
		t.Errorf("stderr = %q", stderr)
	}
	code, stdout, _ = runCLI(t, "whoami", "--service", server.URL, "--format", "json")
	var decoded map[string]any
	if code != 2 || json.Unmarshal([]byte(stdout), &decoded) != nil {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	if unavailable, _ := decoded["unavailable"].(map[string]any); unavailable["retryAfterSeconds"] != float64(30) {
		t.Errorf("json = %v", decoded)
	}
}
