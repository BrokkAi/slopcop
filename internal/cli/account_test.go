package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/service"
)

// typedInTurn stands in for a terminal where the person answers each
// question in turn: a prompt that only looks for a terminal takes none.
func typedInTurn(t *testing.T, answers ...string) {
	t.Helper()
	original := confirmInput
	asked := 0
	confirmInput = func(*cobra.Command) (io.Reader, bool) {
		return readerFunc(func(buffer []byte) (int, error) {
			if asked >= len(answers) {
				return 0, io.EOF
			}
			count := copy(buffer, answers[asked])
			asked++
			return count, nil
		}), true
	}
	t.Cleanup(func() { confirmInput = original })
}

// readerFunc is a reader that hands out one answer a read, as a terminal
// hands out one line.
type readerFunc func([]byte) (int, error)

func (read readerFunc) Read(buffer []byte) (int, error) { return read(buffer) }

// typed stands in for a terminal where the person types answer.
func typed(t *testing.T, answer string) {
	t.Helper()
	original := confirmInput
	confirmInput = func(*cobra.Command) (io.Reader, bool) { return strings.NewReader(answer), true }
	t.Cleanup(func() { confirmInput = original })
}

const (
	personalID = "11111111-1111-4111-8111-111111111111"
	teamID     = "22222222-2222-4222-8222-222222222222"
	widgetsID  = "33333333-3333-4333-8333-333333333333"
	gadgetsID  = "44444444-4444-4444-8444-444444444444"
)

const whoamiBody = `{
	"account": {"id": "a", "username": "dave", "displayName": "Dave", "email": "dave@example.com"},
	"workspace": {"id": "` + personalID + `", "name": "Dave", "kind": "personal", "role": "owner", "current": true},
	"plan": "free",
	"workspaces": [
		{"id": "` + personalID + `", "name": "Dave", "kind": "personal", "role": "owner", "current": true},
		{"id": "` + teamID + `", "name": "Acme team", "kind": "team", "role": "member", "current": false}
	]
}`

// repositoriesBody is the listing of workspaceID, the one the request named,
// or the current workspace, Dave's, when it named none.
func repositoriesBody(workspaceID string) string {
	if workspaceID == "" {
		workspaceID = personalID
	}
	return `{
	"workspaceId": "` + workspaceID + `",
	"activeRepositoryLimit": 1,
	"activeRepositories": 1,
	"canManageRepositories": true,
	"repositories": [
		{"id": "` + widgetsID + `", "provider": "github", "fullName": "Acme/widgets", "enabled": true, "active": true},
		{"id": "` + gadgetsID + `", "provider": "github", "fullName": "Acme/gadgets", "enabled": false, "active": false}
	]
}`
}

type accountCall struct {
	method        string
	path          string
	authorization string
	workspace     string
	body          map[string]any
}

// accountService answers the account routes from fixed bodies, the
// repository listing for the workspace the request named, and records every
// call. answer, when set, replaces the answer to a POST.
func accountService(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, body map[string]any)) (*httptest.Server, *[]accountCall) {
	t.Helper()
	return accountServiceAnswering(t, whoamiBody, answer)
}

// accountServiceAnswering is accountService with whoami answering whoami,
// such as whoamiBody with a plan priced by change.
func accountServiceAnswering(t *testing.T, whoami string, answer func(w http.ResponseWriter, r *http.Request, body map[string]any)) (*httptest.Server, *[]accountCall) {
	t.Helper()
	calls := &[]accountCall{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerSharingOff(w, r) {
			return
		}
		call := accountCall{
			method:        r.Method,
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			workspace:     r.Header.Get("SlopCop-Workspace"),
		}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&call.body); err != nil {
				t.Errorf("decode request: %v", err)
			}
		}
		*calls = append(*calls, call)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/whoami":
			_, _ = w.Write([]byte(whoami))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/repositories":
			_, _ = w.Write([]byte(repositoriesBody(call.workspace)))
		case r.Method == http.MethodPost && answer != nil:
			answer(w, r, call.body)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/workspace":
			_, _ = w.Write([]byte(`{"workspaceId": "` + call.body["workspaceId"].(string) + `"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, calls
}

func TestWhoamiPrintsTheWorkspaceThatBills(t *testing.T) {
	isolateUserConfig(t)
	t.Setenv("SLOPCOP_TOKEN", "secret")
	server, calls := accountService(t, nil)

	code, stdout, stderr := runCLI(t, "whoami", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	want := "Account:   dave <dave@example.com>\n" +
		"Workspace: Dave (personal, owner)\n" +
		"Plan:      Free\n" +
		"Service:   " + server.URL + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if len(*calls) != 1 || (*calls)[0].authorization != "Bearer secret" {
		t.Errorf("calls = %+v", *calls)
	}

	code, stdout, _ = runCLI(t, "whoami", "--format", "json", "--service", server.URL)
	var decoded map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &decoded) != nil {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	if decoded["service"] != server.URL || decoded["plan"] != "free" {
		t.Errorf("json = %v", decoded)
	}
	if workspace := decoded["workspace"].(map[string]any); workspace["id"] != personalID {
		t.Errorf("workspace = %v", workspace)
	}
	if _, listed := decoded["workspaces"]; listed {
		t.Error("whoami json lists every workspace; that is workspace list's job")
	}
}

func TestWorkspaceListMarksThisLogin(t *testing.T) {
	isolateUserConfig(t)
	server, _ := accountService(t, nil)

	code, stdout, stderr := runCLI(t, "workspace", "list", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "* Dave ") || !strings.HasPrefix(lines[1], "  Acme team ") {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.Contains(lines[1], "member") || !strings.HasSuffix(lines[1], teamID) {
		t.Errorf("team line = %q", lines[1])
	}
}

func TestWorkspaceUseBindsTheLoginByName(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)

	typed(t, "y\n")
	code, stdout, stderr := runCLI(t, "workspace", "use", "acme TEAM", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if want := "slopcop: this login now checks in, and bills, Acme team (team)\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	last := (*calls)[len(*calls)-1]
	if last.method != http.MethodPost || last.path != "/v1/workspace" || last.body["workspaceId"] != teamID || len(last.body) != 1 {
		t.Errorf("last call = %+v", last)
	}

	// By id too.
	code, _, _ = runCLI(t, "workspace", "use", personalID, "--service", server.URL)
	if code != 0 || (*calls)[len(*calls)-1].body["workspaceId"] != personalID {
		t.Errorf("by id: exit = %d, calls = %+v", code, *calls)
	}
}

func TestWorkspaceUseRefusesAnUnknownName(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)

	code, stdout, stderr := runCLI(t, "workspace", "use", "Nope", "--service", server.URL)
	if code != 2 || stdout != "" || !strings.Contains(stderr, `no workspace of your account is named "Nope"`) {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	for _, call := range *calls {
		if call.method == http.MethodPost {
			t.Errorf("an unknown name reached the service: %+v", call)
		}
	}
}

func TestFindWorkspaceNeedsAnIDForADuplicateName(t *testing.T) {
	_, err := findWorkspace([]service.Workspace{
		{ID: personalID, Name: "Acme"},
		{ID: teamID, Name: "acme"},
	}, "ACME")
	if err == nil || !strings.Contains(err.Error(), personalID) || !strings.Contains(err.Error(), teamID) {
		t.Errorf("err = %v", err)
	}
}

func TestRepoListShowsEachState(t *testing.T) {
	isolateUserConfig(t)
	server, _ := accountService(t, nil)

	code, stdout, stderr := runCLI(t, "repo", "list", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.HasPrefix(lines[0], "Acme/widgets") || !strings.Contains(lines[0], "active") {
		t.Errorf("widgets = %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "Acme/gadgets") || !strings.Contains(lines[1], "disabled") {
		t.Errorf("gadgets = %q", lines[1])
	}
	if lines[2] != "1 of 1 active." {
		t.Errorf("limit = %q", lines[2])
	}

	code, stdout, _ = runCLI(t, "repo", "list", "--format", "json", "--service", server.URL)
	var decoded map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &decoded) != nil || len(decoded["repositories"].([]any)) != 2 {
		t.Errorf("json: exit = %d, stdout = %q", code, stdout)
	}
}

func TestRepoDisableAndEnableSendTheRepositoryID(t *testing.T) {
	isolateUserConfig(t)
	// Enabling answers not active: the workspace's one active slot is taken.
	server, calls := accountService(t, func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		enabled, _ := json.Marshal(body["enabled"])
		_, _ = w.Write([]byte(`{"repositoryId": "` + body["repositoryId"].(string) +
			`", "fullName": "Acme/gadgets", "enabled": ` + string(enabled) + `, "active": false}`))
	})

	typed(t, "y\n")
	code, stdout, stderr := runCLI(t, "repo", "disable", "acme/GADGETS", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if stderr != "slopcop: using service "+server.URL+"\n"+`Disable Acme/gadgets in "Dave"? It will not be checked there. [y/N] ` {
		t.Errorf("stderr = %q", stderr)
	}
	if stdout != "slopcop: disabled Acme/gadgets\n" {
		t.Errorf("stdout = %q", stdout)
	}
	last := (*calls)[len(*calls)-1]
	if last.path != "/v1/repositories/state" || last.body["repositoryId"] != gadgetsID || last.body["enabled"] != false {
		t.Errorf("last call = %+v", last)
	}

	code, stdout, stderr = runCLI(t, "repo", "enable", gadgetsID, "--service", server.URL)
	if code != 0 || stdout != "slopcop: enabled Acme/gadgets, but it is past the workspace's active limit\n" {
		t.Errorf("exit = %d, stdout = %q", code, stdout)
	}
	if !strings.HasSuffix(stderr, `Enable Acme/gadgets in "Dave"? It will be checked there, within its active limit. [y/N] `) {
		t.Errorf("stderr = %q", stderr)
	}
	if last := (*calls)[len(*calls)-1]; last.body["enabled"] != true {
		t.Errorf("last call = %+v", last)
	}
}

func TestRepoDisableAsksOnceForSeveralAndGoesOnPastAFailure(t *testing.T) {
	isolateUserConfig(t)
	// Widgets fails; gadgets, named after it, is still disabled.
	server, calls := accountService(t, func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if body["repositoryId"] == widgetsID {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code": "conflict", "message": "Acme/widgets changed meanwhile.", "remedy": "Run it again.", "retryable": true}`))
			return
		}
		_, _ = w.Write([]byte(`{"repositoryId": "` + gadgetsID + `", "fullName": "Acme/gadgets", "enabled": false, "active": false}`))
	})

	// Named twice: asked about, and changed, once.
	typed(t, "yes\n")
	code, stdout, stderr := runCLI(t, "repo", "disable", "Acme/widgets", gadgetsID, "acme/widgets", "--service", server.URL)
	if code != 2 {
		t.Errorf("exit = %d, want 2 for the failure", code)
	}
	question := `Disable these 2 repositories in "Dave"? They will not be checked there.` + "\n" +
		"  Acme/widgets\n  Acme/gadgets\nDisable all 2? [y/N] "
	if strings.Count(stderr, "[y/N]") != 1 || !strings.Contains(stderr, question) {
		t.Errorf("stderr = %q, want one question %q", stderr, question)
	}
	if !strings.Contains(stderr, "slopcop: could not disable Acme/widgets:\nAcme/widgets changed meanwhile.\nRun it again.\n") {
		t.Errorf("stderr = %q", stderr)
	}
	if stdout != "slopcop: disabled Acme/gadgets\n" {
		t.Errorf("stdout = %q", stdout)
	}
	var posted []any
	for _, call := range *calls {
		if call.method == http.MethodPost {
			posted = append(posted, call.body["repositoryId"])
		}
	}
	if len(posted) != 2 || posted[0] != widgetsID || posted[1] != gadgetsID {
		t.Errorf("posted = %v", posted)
	}

	// With several, json is a list of what changed.
	code, stdout, _ = runCLI(t, "repo", "disable", "Acme/widgets", "Acme/gadgets", "--format", "json", "--service", server.URL)
	var states []service.RepositoryState
	if code != 2 || json.Unmarshal([]byte(stdout), &states) != nil || len(states) != 1 || states[0].RepositoryID != gadgetsID {
		t.Errorf("json: exit = %d, stdout = %q", code, stdout)
	}
}

func TestRepoDisableAsksAboutTheNamesThatMatch(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		_, _ = w.Write([]byte(`{"repositoryId": "` + body["repositoryId"].(string) + `", "fullName": "Acme/gadgets", "enabled": false, "active": false}`))
	})

	typed(t, "y\n")
	code, stdout, stderr := runCLI(t, "repo", "disable", "Acme/nope", "Acme/gadgets", "--service", server.URL)
	if code != 2 || stdout != "slopcop: disabled Acme/gadgets\n" {
		t.Errorf("exit = %d, stdout = %q", code, stdout)
	}
	if !strings.Contains(stderr, `slopcop: this workspace has no repository "Acme/nope"`) ||
		!strings.Contains(stderr, `Disable Acme/gadgets in "Dave"?`) {
		t.Errorf("stderr = %q", stderr)
	}
	if last := (*calls)[len(*calls)-1]; last.body["repositoryId"] != gadgetsID {
		t.Errorf("last call = %+v", last)
	}
}

func TestRepositoryLabelTellsSameNamesApart(t *testing.T) {
	listed := []service.Repository{
		{ID: widgetsID, Provider: "github", FullName: "Acme/widgets"},
		{ID: gadgetsID, Provider: "gitlab", FullName: "acme/widgets"},
	}
	if got, want := repositoryLabel(listed, listed[1]), "acme/widgets (gitlab "+gadgetsID+")"; got != want {
		t.Errorf("label = %q, want %q", got, want)
	}
	if got := repositoryLabel(listed[:1], listed[0]); got != "Acme/widgets" {
		t.Errorf("label = %q", got)
	}
}

func TestRepoEnableStopsWhenTheLoginMayNotChangeAny(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code": "owner_required", "message": "Only the workspace's owner can enable or disable its repositories.", "remedy": "Ask the workspace's owner.", "retryable": false}`))
	})

	typed(t, "y\n")
	code, _, stderr := runCLI(t, "repo", "enable", "Acme/widgets", "Acme/gadgets", "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, "slopcop: did not try Acme/gadgets\n") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
	posts := 0
	for _, call := range *calls {
		if call.method == http.MethodPost {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("posts = %d, want 1", posts)
	}
}

func TestRepoEnablePrintsTheServiceRemedy(t *testing.T) {
	isolateUserConfig(t)
	server, _ := accountService(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code": "owner_required", "message": "Only the workspace's owner can enable or disable its repositories.", "remedy": "Ask the workspace's owner, or switch to a workspace you own.", "retryable": false}`))
	})

	typed(t, "y\n")
	code, stdout, stderr := runCLI(t, "repo", "enable", "Acme/widgets", "--service", server.URL)
	if code != 2 || stdout != "" {
		t.Fatalf("exit = %d, stdout = %q", code, stdout)
	}
	want := "slopcop: using service " + server.URL + "\n" +
		`Enable Acme/widgets in "Dave"? It will be checked there, within its active limit. [y/N] ` + "Only the workspace's owner can enable or disable its repositories.\n" +
		"Ask the workspace's owner, or switch to a workspace you own.\n" +
		"Name a workspace you own with `--workspace <name>`.\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestRepoRefusesAnUnknownRepository(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)

	code, _, stderr := runCLI(t, "repo", "disable", "Acme/nope", "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, `this workspace has no repository "Acme/nope"`) {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
	for _, call := range *calls {
		if call.method == http.MethodPost {
			t.Errorf("an unknown repository reached the service: %+v", call)
		}
	}
}

func TestAccountCommandsRejectAnUnknownFormat(t *testing.T) {
	isolateUserConfig(t)
	for _, args := range [][]string{{"whoami"}, {"workspace", "list"}, {"repo", "list"}, {"status"}} {
		code, _, stderr := runCLI(t, append(args, "--format", "sarif", "--service", "https://example.invalid")...)
		if code != 2 || !strings.Contains(stderr, "use human or json") {
			t.Errorf("%v: exit = %d, stderr = %q", args, code, stderr)
		}
	}
}

func TestRepoStateChangesNeedATerminal(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)
	posted := func() bool {
		for _, call := range *calls {
			if call.method == http.MethodPost {
				return true
			}
		}
		return false
	}

	// A piped stdin is not a terminal, as for an agent or a CI job.
	pipedStdin(t, "Acme/widgets\n")
	code, stdout, stderr := runCLI(t, "repo", "disable", "Acme/widgets", "--service", server.URL)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "repo disable must be confirmed at a terminal") {
		t.Errorf("no terminal: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	code, stdout, stderr = runCLI(t, "repo", "enable", "Acme/widgets", "--service", server.URL)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "repo enable must be confirmed at a terminal") {
		t.Errorf("no terminal: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	// Anything but y or yes at the terminal is no.
	for _, answer := range []string{"", "\n", "n\n", "N\n", "no\n", "Acme/widgets\n"} {
		for _, use := range []string{"disable", "enable"} {
			typed(t, answer)
			code, stdout, stderr := runCLI(t, "repo", use, "Acme/widgets", "Acme/gadgets", "--service", server.URL)
			if code != 2 || stdout != "" || !strings.Contains(stderr, "nothing was changed") {
				t.Errorf("%s, answer %q: exit = %d, stdout = %q, stderr = %q", use, answer, code, stdout, stderr)
			}
		}
	}
	if posted() {
		t.Error("an unconfirmed change reached the service")
	}
}

// pipedStdin stands in for an agent or a CI job, whose stdin is not a
// terminal.
// nullStdin stands in for a shell that gives the command the null device as
// its stdin.
func nullStdin(t *testing.T) {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = null
	t.Cleanup(func() { os.Stdin = stdin; _ = null.Close() })
}

func pipedStdin(t *testing.T, input string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = writer.WriteString(input)
	_ = writer.Close()
	stdin := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = stdin; _ = reader.Close() })
}

func TestWorkspaceUseNeedsAYesAtATerminal(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)
	posted := func() bool {
		for _, call := range *calls {
			if call.method == http.MethodPost {
				return true
			}
		}
		return false
	}

	pipedStdin(t, "y\n")
	code, stdout, stderr := runCLI(t, "workspace", "use", "Acme team", "--service", server.URL)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "must be confirmed at a terminal") ||
		!strings.Contains(stderr, `pass --workspace "Acme team"`) {
		t.Errorf("no terminal: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	for _, answer := range []string{"", "n\n", "Acme team\n"} {
		typed(t, answer)
		code, _, stderr := runCLI(t, "workspace", "use", "Acme team", "--service", server.URL)
		if code != 2 || !strings.Contains(stderr, `this login still checks in "Dave"`) {
			t.Errorf("answer %q: exit = %d, stderr = %q", answer, code, stderr)
		}
	}
	if posted() {
		t.Error("an unconfirmed binding reached the service")
	}
}

func TestRepoCommandsRunInTheWorkspaceNamed(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		_, _ = w.Write([]byte(`{"repositoryId": "` + body["repositoryId"].(string) + `", "fullName": "Acme/widgets", "enabled": false, "active": false}`))
	})

	// A name is looked up among the account's workspaces; the listing and
	// the change both name the workspace it found.
	code, _, stderr := runCLI(t, "repo", "list", "-w", "acme team", "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	last := (*calls)[len(*calls)-1]
	if last.path != "/v1/repositories" || last.workspace != teamID {
		t.Errorf("list call = %+v", last)
	}
	// The question names the workspace the change is made in, whether the
	// flag gave its name or its id.
	for _, workspace := range []string{"Acme team", teamID} {
		typed(t, "y\n")
		code, _, stderr = runCLI(t, "repo", "disable", "Acme/widgets", "--workspace", workspace, "--service", server.URL)
		if code != 0 {
			t.Fatalf("--workspace %s: exit = %d, stderr = %s", workspace, code, stderr)
		}
		if want := `Disable Acme/widgets in "Acme team"? It will not be checked there.`; !strings.Contains(stderr, want) {
			t.Errorf("--workspace %s: stderr = %q, want %q", workspace, stderr, want)
		}
	}
	for _, call := range *calls {
		if call.path == "/v1/repositories" || call.path == "/v1/repositories/state" {
			if call.workspace != teamID {
				t.Errorf("call = %+v, want workspace %s", call, teamID)
			}
		}
	}

	// $SLOPCOP_WORKSPACE names one when the flag does not, and an unknown
	// name sends nothing.
	t.Setenv("SLOPCOP_WORKSPACE", "Nobody")
	before := len(*calls)
	code, _, stderr = runCLI(t, "repo", "list", "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, `no workspace of your account is named "Nobody"`) {
		t.Errorf("unknown: exit = %d, stderr = %q", code, stderr)
	}
	for _, call := range (*calls)[before:] {
		if call.path == "/v1/repositories" {
			t.Errorf("an unknown workspace still listed: %+v", call)
		}
	}
}

func TestRepoWorkspaceNameFallsBackToTheID(t *testing.T) {
	const otherID = "55555555-5555-4555-8555-555555555555"
	unnamed := strings.Replace(whoamiBody, `"name": "Acme team"`, `"name": ""`, 1)
	for _, tc := range []struct {
		name, whoami, workspaceID, want string
	}{
		{"listed", whoamiBody, teamID, `"Acme team"`},
		{"not listed", whoamiBody, otherID, "workspace " + otherID},
		{"listed without a name", unnamed, teamID, "workspace " + teamID},
		{"whoami fails", "", teamID, "workspace " + teamID},
		{"no id", "", "", "your workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.whoami == "" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.whoami))
			}))
			t.Cleanup(server.Close)
			client, err := service.New(server.URL, "secret", "slopcop/test", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			if got := repoWorkspaceName(cmd, client, tc.workspaceID); got != tc.want {
				t.Errorf("repoWorkspaceName(%s) = %q, want %q", tc.workspaceID, got, tc.want)
			}
		})
	}
}

func TestALoginIsNotSentToAnotherService(t *testing.T) {
	isolateUserConfig(t)
	server, calls := accountService(t, nil)
	if code, _, stderr := runCLI(t, "login", "--token", "prod-token"); code != 0 {
		t.Fatalf("login: exit = %d, stderr = %s", code, stderr)
	}

	code, _, stderr := runCLI(t, "whoami", "--service", server.URL)
	if code != 0 || !strings.Contains(stderr, "slopcop: using service "+server.URL) {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if len(*calls) != 1 || (*calls)[0].authorization != "" {
		t.Fatalf("the hosted service's login went to another service: %+v", *calls)
	}

	if code, _, stderr = runCLI(t, "login", "--service", server.URL, "--token", "local-token"); code != 0 {
		t.Fatalf("login: exit = %d, stderr = %s", code, stderr)
	}
	code, stdout, _ := runCLI(t, "whoami", "--service", server.URL)
	if code != 0 || (*calls)[1].authorization != "Bearer local-token" {
		t.Fatalf("exit = %d, calls = %+v", code, *calls)
	}
	for _, want := range []string{
		"Stored:    https://slopcop.com (signed in, default)\n",
		"Stored:    " + server.URL + " (signed in)\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}
}
