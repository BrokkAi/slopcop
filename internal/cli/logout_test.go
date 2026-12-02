package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/BrokkAi/slopcop/internal/config"
)

// revokingService records each request and answers it with status.
func revokingService(t *testing.T, status int) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func useRealRevoke(t *testing.T) {
	t.Helper()
	revokeLogin = revokeOnService
}

func login(t *testing.T, service, token string) {
	t.Helper()
	if code, _, stderr := runCLI(t, "login", "--service", service, "--token", token); code != 0 {
		t.Fatalf("login %s: exit = %d, stderr = %s", service, code, stderr)
	}
}

func TestLogoutRevokesTheTokenOnItsServiceThenForgetsIt(t *testing.T) {
	isolateUserConfig(t)
	useRealRevoke(t)
	server, seen := revokingService(t, http.StatusNoContent)
	login(t, server.URL, "secret")

	code, stdout, stderr := runCLI(t, "logout", "--service", server.URL)
	if code != 0 || !strings.Contains(stdout, "logged out of "+server.URL) || stderr != "" {
		t.Fatalf("logout: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if got := seen(); len(got) != 1 || got[0] != "DELETE /v1/token Bearer secret" {
		t.Fatalf("service saw %q", got)
	}
	if cfg, err := config.Load(); err != nil || len(cfg.Logins) != 0 {
		t.Fatalf("config = %+v, err = %v", cfg, err)
	}
}

func TestLogoutForgetsTheTokenWhenTheServiceCannotRevokeIt(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			isolateUserConfig(t)
			useRealRevoke(t)
			server, seen := revokingService(t, status)
			login(t, server.URL, "secret")

			code, stdout, stderr := runCLI(t, "logout", "--service", server.URL)
			if code != 0 || !strings.Contains(stdout, "logged out of "+server.URL) {
				t.Fatalf("logout: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
			}
			if !strings.Contains(stderr, "could not revoke the token on "+server.URL) || strings.Contains(stderr, "secret") {
				t.Fatalf("stderr = %q", stderr)
			}
			if len(seen()) != 1 {
				t.Fatalf("service saw %q", seen())
			}
			if cfg, err := config.Load(); err != nil || len(cfg.Logins) != 0 {
				t.Fatalf("config = %+v, err = %v", cfg, err)
			}
		})
	}
}

func TestLogoutForgetsTheTokenWhenTheServiceIsUnreachable(t *testing.T) {
	isolateUserConfig(t)
	useRealRevoke(t)
	server, _ := revokingService(t, http.StatusNoContent)
	address := server.URL
	login(t, address, "secret")
	server.Close()

	code, stdout, stderr := runCLI(t, "logout", "--service", address)
	if code != 0 || !strings.Contains(stdout, "logged out of "+address) || !strings.Contains(stderr, "could not revoke") {
		t.Fatalf("logout: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if cfg, err := config.Load(); err != nil || len(cfg.Logins) != 0 {
		t.Fatalf("config = %+v, err = %v", cfg, err)
	}
}

func TestLogoutAllSendsEachTokenOnlyToItsOwnService(t *testing.T) {
	isolateUserConfig(t)
	useRealRevoke(t)
	first, firstSeen := revokingService(t, http.StatusNoContent)
	second, secondSeen := revokingService(t, http.StatusNoContent)
	login(t, first.URL, "first-token")
	login(t, second.URL, "second-token")

	code, stdout, stderr := runCLI(t, "logout", "--all")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "logged out of") {
		t.Fatalf("logout --all: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if got := firstSeen(); len(got) != 1 || got[0] != "DELETE /v1/token Bearer first-token" {
		t.Fatalf("first service saw %q", got)
	}
	if got := secondSeen(); len(got) != 1 || got[0] != "DELETE /v1/token Bearer second-token" {
		t.Fatalf("second service saw %q", got)
	}
	if cfg, err := config.Load(); err != nil || len(cfg.Logins) != 0 {
		t.Fatalf("config = %+v, err = %v", cfg, err)
	}
}

// A service that redirects the revocation elsewhere never gets the token
// replayed there.
func TestLogoutDoesNotFollowARedirect(t *testing.T) {
	isolateUserConfig(t)
	useRealRevoke(t)
	elsewhere, elsewhereSeen := revokingService(t, http.StatusNoContent)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	login(t, server.URL, "secret")

	code, _, stderr := runCLI(t, "logout", "--service", server.URL)
	if code != 0 || !strings.Contains(stderr, "could not revoke") {
		t.Fatalf("logout: exit = %d, stderr = %q", code, stderr)
	}
	if got := elsewhereSeen(); len(got) != 0 {
		t.Fatalf("the redirect target saw %q", got)
	}
}

// A service served under a path gets the revocation there, also from --all,
// which otherwise knows only each login's origin.
func TestLogoutAllRevokesAtTheDefaultServicesPath(t *testing.T) {
	isolateUserConfig(t)
	useRealRevoke(t)
	server, seen := revokingService(t, http.StatusNoContent)
	service := server.URL + "/slopcop"
	login(t, service, "secret")
	if cfg, err := config.Load(); err != nil || cfg.DefaultService() != service {
		t.Fatalf("default = %q, err = %v", cfg.DefaultService(), err)
	}

	if code, _, stderr := runCLI(t, "logout", "--all"); code != 0 || stderr != "" {
		t.Fatalf("logout --all: exit = %d, stderr = %q", code, stderr)
	}
	if got := seen(); len(got) != 1 || got[0] != "DELETE /slopcop/v1/token Bearer secret" {
		t.Fatalf("service saw %q", got)
	}
}
