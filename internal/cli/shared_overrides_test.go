package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/review"
)

const sharedRepoURL = "https://github.com/BrokkAi/slopcop"

// sharedRequest is one request that reached a shared review override route.
type sharedRequest struct {
	method, path, query, workspace string
	raw                            string
	body                           map[string]any
}

// sharedService answers checks, whoami and the shared review override
// routes, and records what reaches the latter.
type sharedService struct {
	*httptest.Server
	mu       sync.Mutex
	requests []sharedRequest
	// list is the GET answer; listStatus, when set, fails it instead.
	list       string
	listStatus int
	// shareStatus, when set, fails a share; shareAnswer replaces its answer.
	shareStatus int
	shareAnswer string
	undoStatus  int
	// undoAnswer is the status an undo answers with, "undone" when empty.
	undoAnswer string
}

const emptySharedList = `{"sharing":"on","repository":{"fullName":"BrokkAi/slopcop"},"overrides":[],"undone":[]}`

func newSharedService(t *testing.T) *sharedService {
	t.Helper()
	// These tests are of what a check sends, not of how long it waits: a slow
	// runner must not run out the bound and leave sends for the next check.
	previous := sharedSyncTimeout
	sharedSyncTimeout = 30 * time.Second
	t.Cleanup(func() { sharedSyncTimeout = previous })
	s := &sharedService{list: emptySharedList}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/whoami" {
			_, _ = w.Write([]byte(`{"workspace":{"id":"` + whoamiWorkspace + `","name":"Acme team"},"workspaces":[{"id":"` + whoamiWorkspace + `","name":"Acme team"}]}`))
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/v1/review-overrides") {
			_, _ = w.Write([]byte(`{"checkId":"` + trackedCheckID + `","status":"clean","baseCommit":"0123456789abcdef0123456789abcdef01234567","applied":true,"summary":{"files":1,"newFindings":0},"findings":[],"incomplete":[]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		request := sharedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, workspace: r.Header.Get("SlopCop-Workspace"), raw: string(raw)}
		_ = json.Unmarshal(raw, &request.body)
		s.mu.Lock()
		s.requests = append(s.requests, request)
		list, listStatus, shareStatus, shareAnswer, undoStatus, undoAnswer := s.list, s.listStatus, s.shareStatus, s.shareAnswer, s.undoStatus, s.undoAnswer
		if undoAnswer == "" {
			undoAnswer = "undone"
		}
		s.mu.Unlock()
		fail := func(status int) bool {
			if status == 0 {
				return false
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"code":"internal","message":"no"}`))
			return true
		}
		switch {
		case r.Method == http.MethodGet:
			if !fail(listStatus) {
				_, _ = w.Write([]byte(list))
			}
		case strings.HasSuffix(r.URL.Path, "/undo"):
			if !fail(undoStatus) {
				_, _ = w.Write([]byte(`{"status":"` + undoAnswer + `"}`))
			}
		default:
			if fail(shareStatus) {
				return
			}
			if shareAnswer != "" {
				_, _ = w.Write([]byte(shareAnswer))
				return
			}
			answer := map[string]any{"status": "shared", "override": map[string]any{
				"key": request.body["key"], "finding": request.body["finding"], "reason": request.body["reason"],
				"lineFingerprints": request.body["lineFingerprints"], "createdAt": "2026-12-07T10:00:00Z",
				"createdBy": map[string]any{"username": "dave", "displayName": "Dave B"}, "actor": request.body["actor"],
				"checkId": request.body["checkId"], "cliVersion": request.body["cliVersion"],
			}}
			_ = json.NewEncoder(w).Encode(answer)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *sharedService) set(change func(*sharedService)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// seen are the requests so far, and forgets them.
func (s *sharedService) seen() []sharedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := s.requests
	s.requests = nil
	return requests
}

// sharedRepo is a checkout whose reviewer reports one finding that cites
// change.txt:3-4, with a login.
func sharedRepo(t *testing.T, agent string) string {
	t.Helper()
	repo := trackedRepo(t, agent)
	writeFile(t, repo, "change.txt", "one\ntwo\nthree\nfour\nfive\nsix\nseven\n")
	return repo
}

func fingerprintOf(line string) string {
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:4])
}

// overrideEntry is the clone's override with the id, or nil.
func overrideEntry(t *testing.T, repo, id string) *review.FindingOverride {
	t.Helper()
	overrides, err := review.LoadFindingOverrides(repo)
	if err != nil {
		t.Fatal(err)
	}
	for i := range overrides {
		if overrides[i].ID == id {
			return &overrides[i]
		}
	}
	return nil
}

// checkedReview runs a check and returns its exit code and review.
func checkedReview(t *testing.T, repo string, server *sharedService, extra ...string) (int, map[string]any, string) {
	t.Helper()
	code, stdout, stderr := runCLI(t, append([]string{"check", "--root", repo, "--service", server.URL, "--format", "json"}, extra...)...)
	var doc struct {
		Review map[string]any `json:"review"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("check output: %v\n%s\n%s", err, stdout, stderr)
	}
	return code, doc.Review, stderr
}

func TestOverrideSharesTheFindingAndItsReasonWithoutCode(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	if code, _, stderr := checkedReview(t, repo, server); code != 1 {
		t.Fatalf("check: exit %d: %s", code, stderr)
	}
	id := checkedFindingID(t, repo)
	// The check itself sent the repository URL and nothing else.
	for _, request := range server.seen() {
		if request.method != http.MethodGet || request.query != "repoUrl=https%3A%2F%2Fgithub.com%2FBrokkAi%2Fslopcop" || request.raw != "" {
			t.Fatalf("the check sent %+v", request)
		}
	}

	long := "`" + strings.Repeat("k", 41) + "`"
	reason := "does not hold:\n```\ntoken := \"hunter2\"\n```\nsee " + long + " and `short`"
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", reason)
	if code != 0 || stderr != "" {
		t.Fatalf("override: exit %d, stderr %q", code, stderr)
	}
	for _, want := range []string{
		"slopcop: overrode review finding " + id,
		"slopcop: the override is shared with workspace \"Acme team\": every member's later reviews of BrokkAi/slopcop leave the finding out too",
		"Pass --local to keep an override in this clone; an owner or manager can turn sharing off in the workspace's settings.",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	requests := server.seen()
	if len(requests) != 1 || requests[0].method != http.MethodPost || requests[0].path != "/v1/review-overrides" {
		t.Fatalf("requests = %+v", requests)
	}
	want := map[string]any{
		"repoUrl": sharedRepoURL,
		"key":     id,
		"finding": map[string]any{
			"priority": "P2", "path": "change.txt", "startLine": float64(3), "endLine": float64(4),
			"title":   "npm can publish a newer version than the latest GitHub release",
			"message": "The setup script compares the installed npm package with the latest GitHub release, so when the npm job publishes before goreleaser creates the release, the check reports a newer version that does not exist yet.",
		},
		"reason":           "does not hold: [code omitted] see [code omitted] and `short`",
		"lineFingerprints": []any{fingerprintOf("three"), fingerprintOf("four")},
		"checkId":          trackedCheckID,
		"cliVersion":       "test",
		"actor":            map[string]any{"kind": "person"},
	}
	if !reflect.DeepEqual(requests[0].body, want) {
		t.Fatalf("body = %s", requests[0].raw)
	}
	if strings.Contains(requests[0].raw, "hunter2") || strings.Contains(requests[0].raw, "kkkk") {
		t.Fatalf("code left the machine: %s", requests[0].raw)
	}
	entry := overrideEntry(t, repo, id)
	if entry == nil || entry.Shared == nil || entry.Shared.Origin != review.OriginLocal || entry.Shared.CreatedBy.Name() != "Dave B" || entry.Reason != reason {
		t.Fatalf("entry = %+v", entry)
	}

	// The reason again, by an agent: the service says updated, and the
	// longer notice is not repeated.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "session-1")
	server.set(func(s *sharedService) { s.shareAnswer = `{"status":"updated"}` })
	code, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "a new reason", "-w", answerWorkspace)
	if code != 0 || !strings.Contains(stdout, "slopcop: the override is shared with the workspace: its later reviews of BrokkAi/slopcop leave the finding out too. Pass --local to keep an override in this clone.\n") ||
		strings.Contains(stdout, "Acme team") {
		t.Fatalf("second override: exit %d: %s", code, stdout)
	}
	requests = server.seen()
	if len(requests) != 1 || requests[0].workspace != answerWorkspace || requests[0].body["reason"] != "a new reason" ||
		!reflect.DeepEqual(requests[0].body["actor"], map[string]any{"kind": "agent", "harness": "claude-code"}) {
		t.Fatalf("requests = %+v", requests)
	}

	code, stdout, _ = runCLI(t, "override", "--root", repo, "--list")
	if code != 0 || !strings.Contains(stdout, "(shared, overridden ") || !strings.Contains(stdout, ", agent (claude-code), in this clone, check "+trackedCheckID+")\n    Reason: a new reason\n") ||
		!strings.Contains(stdout, "undoing a shared one undoes it for the workspace") {
		t.Fatalf("list:\n%s", stdout)
	}
	code, stdout, _ = runCLI(t, "override", "--root", repo, "--list", "--format", "json")
	var listed struct {
		Overrides []struct {
			ID     string `json:"id"`
			Scope  string `json:"scope"`
			Reason string `json:"reason"`
			Shared struct {
				Origin string `json:"origin"`
				Actor  struct {
					Kind, Harness string
				} `json:"actor"`
				CheckID string `json:"checkId"`
			} `json:"shared"`
		} `json:"overrides"`
	}
	if err := json.Unmarshal([]byte(stdout), &listed); code != 0 || err != nil || len(listed.Overrides) != 1 {
		t.Fatalf("json list: %v\n%s", err, stdout)
	}
	if o := listed.Overrides[0]; o.Scope != "shared" || o.Shared.Origin != "local" || o.Shared.Actor.Kind != "agent" || o.Shared.Actor.Harness != "claude-code" || o.Shared.CheckID != trackedCheckID {
		t.Fatalf("listed = %+v", o)
	}
}

func TestLocalKeepsAnOverrideInTheClone(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.seen()

	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong", "--local")
	if code != 0 || stderr != "" || strings.Contains(stdout, "shared") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if requests := server.seen(); len(requests) != 0 {
		t.Fatalf("--local sent %+v", requests)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared != nil || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("entry = %+v", entry)
	}
	code, stdout, _ = runCLI(t, "override", "--root", repo, "--list")
	if code != 0 || !strings.Contains(stdout, "(local, overridden ") || strings.Contains(stdout, "undoes it for the workspace") {
		t.Fatalf("list:\n%s", stdout)
	}
	// A later check does not upload it either: only the read goes out.
	checkedReview(t, repo, server)
	for _, request := range server.seen() {
		if request.method != http.MethodGet {
			t.Fatalf("the check sent %+v", request)
		}
	}
	// Undoing it tells the workspace nothing.
	if code, _, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); code != 0 || len(server.seen()) != 0 {
		t.Fatalf("undo of a local override: exit %d", code)
	}
	for _, args := range [][]string{{"--local", "--reason", "x"}, {"--local", "--list"}, {"--all"}, {id, "--share", "--all"}, {"--share"}, {"--share", id, "--reason", "x"}} {
		if code, _, stderr := runCLI(t, append([]string{"override", "--root", repo}, args...)...); code == 0 || stderr == "" {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

// --local sends nothing to a workspace that tracks reviews either.
func TestLocalSendsNoTrackedDisposition(t *testing.T) {
	repo := trackedRepo(t, "findings")
	server := newTrackingService(t, "findings", nil)
	runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json")
	id := checkedFindingID(t, repo)
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong", "--local"); code != 0 {
		t.Fatalf("override: %d %s", code, stderr)
	}
	if _, dispositions := server.counts(); dispositions != 0 {
		t.Fatalf("--local sent %d dispositions", dispositions)
	}
}

func TestAFindingThatCitesNoLinesIsNotShared(t *testing.T) {
	repo := sharedRepo(t, "findings")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.seen()

	code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if code != 0 || !strings.HasSuffix(stdout, "slopcop: the override stays in this clone: the finding cites no file and line range, so it is not shared with the workspace.\n") {
		t.Fatalf("exit %d: %s", code, stdout)
	}
	if code, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", id); code != 0 || !strings.Contains(stdout, "1 finding override stays in this clone") {
		t.Fatalf("share: exit %d: %s", code, stdout)
	}
	if requests := server.seen(); len(requests) != 0 {
		t.Fatalf("an uncited finding was sent: %+v", requests)
	}
}

func TestSharingOffLeavesTheOverrideInTheClone(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareAnswer = `{"status":"off"}` })

	code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if code != 0 || !strings.HasSuffix(stdout, "slopcop: the override stays in this clone: the workspace does not share review overrides. An owner or manager can turn on shared review overrides in the workspace's settings.\n") {
		t.Fatalf("exit %d: %s", code, stdout)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared != nil {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestAFullWorkspaceLeavesTheOverrideInTheClone(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareAnswer = `{"status":"full"}` })

	code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if code != 0 || !strings.Contains(stdout, "the override stays in this clone: the workspace already shares as many overrides of this repository as a review reads.") {
		t.Fatalf("exit %d: %s", code, stdout)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared != nil {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestAShareThatGetsNoAnswerIsQueuedAndSentByTheNextCheck(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)

	// A refusal is dropped: sending it again would be refused again.
	server.set(func(s *sharedService) { s.shareStatus = http.StatusUnprocessableEntity })
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "the service did not take it for the workspace") || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("refused share: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
	code, stdout, stderr = runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "still wrong")
	if code != 0 || stderr != "" || !strings.HasSuffix(stdout, "slopcop: the service did not answer, so the override is not shared with the workspace yet; the next `slopcop check` that reviews sends it.\n") {
		t.Fatalf("failed share: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	queued := review.QueuedSharedSends(repo)
	if len(queued) != 1 || queued[0].Kind != review.SendShare || queued[0].Key != id || queued[0].Service != server.URL {
		t.Fatalf("queued = %+v", queued)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared != nil {
		t.Fatalf("an unsent override is marked shared, or gone: %+v", entry)
	}
	// Still failing: the check is what it would have been, and the send waits.
	server.seen()
	if code, _, stderr := checkedReview(t, repo, server); code != 0 {
		t.Fatalf("check with the service failing: exit %d: %s", code, stderr)
	}
	if len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatal("the send was dropped while the service still failed")
	}

	server.seen()
	server.set(func(s *sharedService) { s.shareStatus = 0 })
	checkedReview(t, repo, server)
	requests := server.seen()
	if len(requests) != 2 || requests[0].method != http.MethodPost || requests[0].body["key"] != id || requests[0].body["reason"] != "still wrong" || requests[1].method != http.MethodGet {
		t.Fatalf("requests = %+v", requests)
	}
	if len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatal("the send is still queued")
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Origin != review.OriginLocal {
		t.Fatalf("entry = %+v", entry)
	}
}

// memberOverride is the list answer with one override another member's agent
// made of the finding.
func memberOverride(id string) string {
	return `{"sharing":"on","repository":{"fullName":"BrokkAi/slopcop"},"undone":[],"overrides":[{
		"key":"` + id + `",
		"finding":{"priority":"P2","path":"change.txt","startLine":3,"endLine":4,"title":"npm can publish a newer version than the latest GitHub release","message":"The setup script compares versions."},
		"reason":"the npm job needs goreleaser",
		"lineFingerprints":["` + fingerprintOf("three") + `","` + fingerprintOf("four") + `"],
		"createdAt":"2026-12-06T09:30:00Z",
		"createdBy":{"username":"ada","displayName":"Ada L"},
		"actor":{"kind":"agent","harness":"claude-code"},
		"checkId":"` + trackedCheckID + `","cliVersion":"v0.9.0"}]}`
}

func undoneBy(id string) string {
	return `{"sharing":"on","repository":{"fullName":"BrokkAi/slopcop"},"overrides":[],"undone":[{"key":"` + id + `","undoneAt":"2026-12-07T08:00:00Z","undoneBy":{"username":"grace","displayName":"Grace H"}}]}`
}

func TestAMembersOverrideLeavesTheFindingOutInAnotherClone(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	if code, _, _ := checkedReview(t, repo, server); code != 1 {
		t.Fatalf("first check: exit %d", code)
	}
	id := checkedFindingID(t, repo)

	// --mode static reviews nothing, so it reads nothing.
	server.seen()
	runCLI(t, "check", "--root", repo, "--service", server.URL, "--mode", "static", "--format", "json")
	if requests := server.seen(); len(requests) != 0 {
		t.Fatalf("a static check read the shared overrides: %+v", requests)
	}

	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	code, reviewed, stderr := checkedReview(t, repo, server)
	if code != 0 || reviewed["status"] != "clean" {
		t.Fatalf("check with a member's override: exit %d, review %v: %s", code, reviewed, stderr)
	}
	left := reviewed["overridden"].([]any)[0].(map[string]any)
	if left["overrideId"] != id || left["sharedBy"] != "Ada L" || left["actor"] != "agent (claude-code)" || left["reason"] != "the npm job needs goreleaser" {
		t.Fatalf("overridden = %v", left)
	}
	// Reading it sent the repository URL only, in mode ai as well.
	checkedReview(t, repo, server, "--mode", "ai")
	for _, request := range server.seen() {
		if request.method != http.MethodGet || request.query != "repoUrl=https%3A%2F%2Fgithub.com%2FBrokkAi%2Fslopcop" || request.raw != "" {
			t.Fatalf("the check sent %+v", request)
		}
	}
	code, shown, _ := runCLI(t, "review", "show", "--root", repo)
	if code != 0 || !strings.Contains(shown, "1 finding left out: it matches a finding you or your workspace overrode") ||
		!strings.Contains(shown, "(matches overridden "+id+")\n      Overridden for the workspace by Ada L, agent (claude-code): the npm job needs goreleaser\n") {
		t.Fatalf("review show:\n%s", shown)
	}
	code, listed, _ := runCLI(t, "override", "--root", repo, "--list")
	if code != 0 || !strings.Contains(listed, "(shared, overridden 2026-12-06 09:30 UTC by Ada L, agent (claude-code), check "+trackedCheckID+")\n    Reason: the npm job needs goreleaser\n") {
		t.Fatalf("list:\n%s", listed)
	}

	// The service away: the list last read stands, and the check is not held.
	server.set(func(s *sharedService) { s.listStatus = http.StatusServiceUnavailable })
	code, reviewed, stderr = checkedReview(t, repo, server, "--verbose")
	if code != 0 || reviewed["status"] != "clean" || !strings.Contains(stderr, "slopcop: shared review overrides: not read, so the list of ") {
		t.Fatalf("offline check: exit %d, review %v: %s", code, reviewed["status"], stderr)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared.Origin != review.OriginSynced {
		t.Fatalf("entry = %+v", entry)
	}

	// A member undid it: it goes from this clone and the finding is back.
	server.set(func(s *sharedService) { s.listStatus, s.list = 0, undoneBy(id) })
	code, reviewed, _ = checkedReview(t, repo, server)
	if code != 1 || reviewed["status"] != "findings" || reviewed["overridden"] != nil || overrideEntry(t, repo, id) != nil {
		t.Fatalf("after the undo: exit %d, review %v", code, reviewed)
	}

	// Back again, then the workspace turns sharing off.
	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	if code, _, _ = checkedReview(t, repo, server); code != 0 || overrideEntry(t, repo, id) == nil {
		t.Fatalf("shared again: exit %d", code)
	}
	server.set(func(s *sharedService) {
		s.list = `{"sharing":"off","repository":{"fullName":"BrokkAi/slopcop"},"overrides":[],"undone":[]}`
	})
	if code, reviewed, _ = checkedReview(t, repo, server); code != 1 || reviewed["status"] != "findings" || overrideEntry(t, repo, id) != nil {
		t.Fatalf("sharing off: exit %d, review %v", code, reviewed["status"])
	}
}

func TestUndoOfASharedOverrideUndoesItForTheWorkspace(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	// One a member made, which arrived by sync.
	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	checkedReview(t, repo, server)
	server.seen()

	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	if code != 0 || stderr != "" || !strings.HasSuffix(stdout, "slopcop: the override was shared, so it is undone for the workspace: every member's later reviews may report the finding again.\n") {
		t.Fatalf("undo: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	requests := server.seen()
	want := map[string]any{"repoUrl": sharedRepoURL, "key": id, "cliVersion": "test", "actor": map[string]any{"kind": "person"}}
	if len(requests) != 1 || requests[0].path != "/v1/review-overrides/undo" || !reflect.DeepEqual(requests[0].body, want) {
		t.Fatalf("requests = %+v", requests)
	}

	// One made here: the undo gets no answer, waits, and goes with a check.
	server.set(func(s *sharedService) { s.list = emptySharedList })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	server.set(func(s *sharedService) { s.undoStatus = http.StatusInternalServerError })
	code, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	if code != 0 || !strings.Contains(stdout, "the override is not undone for the workspace yet; the next `slopcop check` that reviews sends the undo.") {
		t.Fatalf("failed undo: exit %d: %s", code, stdout)
	}
	if queued := review.QueuedSharedSends(repo); len(queued) != 1 || queued[0].Kind != review.SendUndo {
		t.Fatalf("queued = %+v", queued)
	}
	server.seen()
	server.set(func(s *sharedService) { s.undoStatus = 0 })
	checkedReview(t, repo, server)
	requests = server.seen()
	if len(requests) != 2 || requests[0].path != "/v1/review-overrides/undo" || requests[0].body["key"] != id || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v", requests)
	}

}

// A share that got no answer may still have reached the workspace, so its
// undo is sent too, and waits in its place when that gets no answer either.
func TestUndoAfterAnUnansweredShareIsSentOrQueuedInItsPlace(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	unanswered := func() {
		t.Helper()
		server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
		runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
		if queued := review.QueuedSharedSends(repo); len(queued) != 1 || queued[0].Kind != review.SendShare {
			t.Fatalf("queued = %+v", queued)
		}
		server.seen()
	}

	// The workspace never had it: the undo says so, quietly, and nothing waits.
	unanswered()
	server.set(func(s *sharedService) { s.undoAnswer = "not_shared" })
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	if code != 0 || stderr != "" || strings.Contains(stdout, "workspace") {
		t.Fatalf("undo: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	requests := server.seen()
	if len(requests) != 1 || requests[0].path != "/v1/review-overrides/undo" || requests[0].body["key"] != id || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v, queued = %+v", requests, review.QueuedSharedSends(repo))
	}

	// No answer to the undo either: it replaces the share in the queue, and
	// the next check sends it instead.
	unanswered()
	server.set(func(s *sharedService) { s.undoStatus = http.StatusBadGateway })
	runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	if queued := review.QueuedSharedSends(repo); len(queued) != 1 || queued[0].Kind != review.SendUndo || queued[0].Key != id {
		t.Fatalf("queued = %+v", queued)
	}
	server.seen()
	server.set(func(s *sharedService) { s.shareStatus, s.undoStatus = 0, 0 })
	checkedReview(t, repo, server)
	requests = server.seen()
	if len(requests) != 2 || requests[0].path != "/v1/review-overrides/undo" || requests[1].method != http.MethodGet || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v", requests)
	}
}

// An undo that cannot reach the workspace waits, addressed to where the
// override was shared, and the workspace's copy does not come back meanwhile.
func TestUndoWithoutALoginWaitsForACheckThatHasOne(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	checkedReview(t, repo, server)
	server.seen()

	token := os.Getenv("SLOPCOP_TOKEN")
	t.Setenv("SLOPCOP_TOKEN", "")
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	if code != 0 || stderr != "" || !strings.HasSuffix(stdout, "slopcop: the workspace was not told (not signed in), so the override is not undone for it yet; the next `slopcop check` that reviews sends the undo.\n") {
		t.Fatalf("undo: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	queued := review.QueuedSharedSends(repo)
	if len(server.seen()) != 0 || len(queued) != 1 || queued[0].Kind != review.SendUndo || queued[0].Service != server.URL || !strings.Contains(string(queued[0].Body), sharedRepoURL) {
		t.Fatalf("queued = %+v", queued)
	}
	// Run again, it is honest: the clone no longer has the override.
	if code, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); code != 0 || !strings.Contains(stdout, "is not overridden; nothing changed") {
		t.Fatalf("second undo: exit %d: %s", code, stdout)
	}

	// Signed in, but the undo still gets no answer: the list has the
	// override, and it stays out of the clone.
	t.Setenv("SLOPCOP_TOKEN", token)
	server.set(func(s *sharedService) { s.undoStatus = http.StatusBadGateway })
	checkedReview(t, repo, server)
	if entry := overrideEntry(t, repo, id); entry != nil || len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatalf("an override whose undo waits came back: %+v", entry)
	}
	server.seen()
	server.set(func(s *sharedService) { s.undoStatus, s.list = 0, emptySharedList })
	checkedReview(t, repo, server)
	requests := server.seen()
	if len(requests) != 2 || requests[0].path != "/v1/review-overrides/undo" || requests[0].body["key"] != id || requests[0].body["repoUrl"] != sharedRepoURL || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v", requests)
	}
}

// The list kept for a check that cannot reach the service must not go back
// on an undo or a share the service has answered since.
func TestTheKeptListDoesNotGoBackOnAnAnsweredUndoOrShare(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	checkedReview(t, repo, server)
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); code != 0 || !strings.Contains(stdout, "undone for the workspace") {
		t.Fatalf("undo: exit %d: %s", code, stdout)
	}
	server.set(func(s *sharedService) { s.listStatus = http.StatusBadGateway })
	if _, _, stderr := checkedReview(t, repo, server, "--verbose"); !strings.Contains(stderr, "so the list of ") || overrideEntry(t, repo, id) != nil {
		t.Fatalf("the kept list brought an undone override back: %s", stderr)
	}

	// One made here that a member undid, then shared again by its id.
	server.set(func(s *sharedService) { s.listStatus, s.list = 0, emptySharedList })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	server.set(func(s *sharedService) { s.list = undoneBy(id) })
	checkedReview(t, repo, server)
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || !entry.Shared.Undone {
		t.Fatalf("entry = %+v", entry)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", id); code != 0 || !strings.Contains(stdout, "shared 1 finding override") {
		t.Fatalf("share: exit %d: %s", code, stdout)
	}
	server.set(func(s *sharedService) { s.listStatus = http.StatusBadGateway })
	checkedReview(t, repo, server)
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Undone {
		t.Fatalf("the kept list marked a shared override undone again: %+v", entry)
	}
}

const otherWorkspace = "9f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f"

// A synced override is of the workspace it was read in: a check in another
// does not apply it, even one that cannot read that workspace's list.
func TestASyncedOverrideDoesNotApplyInAnotherWorkspace(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.list = memberOverride(id) })
	if code, _, _ := checkedReview(t, repo, server); code != 0 {
		t.Fatalf("exit %d", code)
	}
	entry := overrideEntry(t, repo, id)
	if entry == nil || entry.Shared == nil || entry.Shared.Service != server.URL || entry.Shared.Workspace != "" || entry.Shared.RepoURL != sharedRepoURL {
		t.Fatalf("entry = %+v", entry)
	}
	server.set(func(s *sharedService) { s.listStatus = http.StatusBadGateway })
	code, doc, stderr := checkedReview(t, repo, server, "--workspace", otherWorkspace)
	if code != 1 || doc["status"] != "findings" || overrideEntry(t, repo, id) != nil {
		t.Fatalf("exit %d, review %v: %s", code, doc, stderr)
	}
}

// An answer from one workspace is not the latest word in another: a send
// that waits for the other still goes.
func TestAnAnswerFromOneWorkspaceLeavesAnothersQueuedSend(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	server.set(func(s *sharedService) { s.shareStatus = 0 })
	if code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--workspace", otherWorkspace, "--share", id); code != 0 || !strings.Contains(stdout, "shared 1 finding override") {
		t.Fatalf("share: exit %d: %s%s", code, stdout, stderr)
	}
	queued := review.QueuedSharedSends(repo)
	if len(queued) != 1 || queued[0].Kind != review.SendShare || queued[0].Workspace != "" {
		t.Fatalf("queued = %+v", queued)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Workspace != otherWorkspace {
		t.Fatalf("entry = %+v", entry)
	}
	// Undone here, the undo goes where it was shared and where a share may
	// have arrived, and the send that waited goes with it.
	server.seen()
	runCLI(t, "override", "--root", repo, "--service", server.URL, "--workspace", otherWorkspace, "--undo", id)
	requests := server.seen()
	if len(requests) != 2 || requests[0].path != "/v1/review-overrides/undo" || requests[0].workspace != otherWorkspace ||
		requests[1].path != "/v1/review-overrides/undo" || requests[1].workspace != "" || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v, queued = %+v", requests, review.QueuedSharedSends(repo))
	}
}

// Shared with one workspace and then another, an override records only the
// later. Its undo from the first tells both, and says which.
func TestUndoTellsTheCommandsWorkspaceAndTheRecordedOne(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	sharedWithBoth := func() {
		t.Helper()
		runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
		runCLI(t, "override", "--root", repo, "--service", server.URL, "--workspace", otherWorkspace, "--share", "--all")
		if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Workspace != otherWorkspace {
			t.Fatalf("entry = %+v", entry)
		}
		server.seen()
	}
	sharedWithBoth()
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id)
	want := "slopcop: the undo was sent to workspace " + otherWorkspace + " and the login's workspace: the override was shared with workspace " + otherWorkspace + " and the login's workspace, where every member's later reviews may report the finding again.\n"
	if code != 0 || stderr != "" || !strings.HasSuffix(stdout, want) {
		t.Fatalf("undo: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	requests := server.seen()
	if len(requests) != 2 || requests[0].path != "/v1/review-overrides/undo" || requests[1].path != "/v1/review-overrides/undo" ||
		requests[0].workspace != otherWorkspace || requests[1].workspace != "" || requests[0].body["key"] != id || requests[1].body["repoUrl"] != sharedRepoURL {
		t.Fatalf("requests = %+v", requests)
	}

	// A workspace that never had it says so, harmlessly.
	sharedWithBoth()
	server.set(func(s *sharedService) { s.undoAnswer = "not_shared" })
	if _, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); !strings.HasSuffix(stdout, "slopcop: the undo was sent to workspace "+otherWorkspace+" and the login's workspace.\n") {
		t.Fatalf("stdout = %q", stdout)
	}

	// Each undo that gets no answer waits for its own workspace.
	server.set(func(s *sharedService) { s.undoAnswer = "" })
	sharedWithBoth()
	server.set(func(s *sharedService) { s.undoStatus = http.StatusBadGateway })
	if _, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); !strings.HasSuffix(stdout, "slopcop: the undo for workspace "+otherWorkspace+" and the login's workspace got no answer, so the override is not undone there yet; the next `slopcop check` that reviews sends it.\n") {
		t.Fatalf("stdout = %q", stdout)
	}
	queued := review.QueuedSharedSends(repo)
	if len(queued) != 2 || queued[0].Kind != review.SendUndo || queued[1].Kind != review.SendUndo || queued[0].Workspace != otherWorkspace || queued[1].Workspace != "" {
		t.Fatalf("queued = %+v", queued)
	}
	server.seen()
	server.set(func(s *sharedService) { s.undoStatus = 0 })
	checkedReview(t, repo, server)
	if requests = server.seen(); len(requests) != 3 || requests[0].workspace != otherWorkspace || requests[1].workspace != "" || len(review.QueuedSharedSends(repo)) != 0 {
		t.Fatalf("requests = %+v", requests)
	}
}

func TestAnOverrideMadeHereThatAMemberUndidStaysAndIsNotSentAgain(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")

	server.set(func(s *sharedService) { s.list = undoneBy(id) })
	server.seen()
	code, reviewed, stderr := checkedReview(t, repo, server)
	if code != 0 || reviewed["status"] != "clean" || !strings.Contains(stderr, "slopcop: a member undid 1 finding override of this clone for the workspace ("+id+"); it still holds here.") {
		t.Fatalf("check: exit %d, review %v: %s", code, reviewed["status"], stderr)
	}
	// It is the clone's own again, so the report does not name the workspace.
	if left := reviewed["overridden"].([]any)[0].(map[string]any); left["sharedBy"] != nil || left["reason"] != nil {
		t.Fatalf("overridden = %v", left)
	}
	code, listed, _ := runCLI(t, "override", "--root", repo, "--list")
	if code != 0 || !strings.Contains(listed, "(local, undone for the workspace by Grace H; was shared, overridden 2026-12-07 10:00 UTC by Dave B, person, in this clone, check "+trackedCheckID+")") {
		t.Fatalf("list:\n%s", listed)
	}
	// Neither a check nor --share --all sends it again.
	checkedReview(t, repo, server)
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", "--all"); code != 0 || !strings.Contains(stdout, "nothing to share") {
		t.Fatalf("share --all: exit %d: %s", code, stdout)
	}
	for _, request := range server.seen() {
		if request.method != http.MethodGet {
			t.Fatalf("an override a member undid was sent again: %+v", request)
		}
	}
	// By its id it is, and the mark goes.
	code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", id)
	if code != 0 || !strings.Contains(stdout, "slopcop: shared 1 finding override with the workspace") {
		t.Fatalf("share: exit %d: %s", code, stdout)
	}
	if requests := server.seen(); len(requests) != 1 || requests[0].method != http.MethodPost || requests[0].body["key"] != id {
		t.Fatalf("requests = %+v", requests)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Undone {
		t.Fatalf("entry = %+v", entry)
	}
	// Undoing one a member already undid tells the workspace nothing new.
	server.set(func(s *sharedService) { s.list = undoneBy(id) })
	checkedReview(t, repo, server)
	server.seen()
	if code, stdout, _ = runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); code != 0 || strings.Contains(stdout, "workspace") || len(server.seen()) != 0 {
		t.Fatalf("undo: exit %d: %s", code, stdout)
	}
}

func TestShareAllPublishesTheClonesOwnOverrides(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong", "--local")
	server.seen()

	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", "--all")
	if code != 0 || stdout != "slopcop: shared 1 finding override with the workspace: its later reviews of BrokkAi/slopcop leave them out too\n" {
		t.Fatalf("share --all: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if requests := server.seen(); len(requests) != 1 || requests[0].body["key"] != id || requests[0].body["reason"] != "wrong" {
		t.Fatalf("requests = %+v", requests)
	}
	if code, _, stderr = runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", "rv-0123456789ab"); code == 0 || !strings.Contains(stderr, "is not overridden in this clone") {
		t.Fatalf("share of an unknown id: exit %d: %s", code, stderr)
	}
	// Without a login nothing can be shared, and the command says so.
	t.Setenv("SLOPCOP_TOKEN", "")
	runCLI(t, "override", "--root", repo, "--undo", id)
	runCLI(t, "override", "--root", repo, id, "--reason", "wrong")
	if code, _, stderr = runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", id); code == 0 || !strings.Contains(stderr, "nothing was shared: not signed in") {
		t.Fatalf("share without a login: exit %d: %s", code, stderr)
	}
}

// Without a login an override is the clone's, and says nothing of sharing.
func TestOverrideWithoutALoginStaysQuietAndLocal(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.seen()
	t.Setenv("SLOPCOP_TOKEN", "")
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if code != 0 || stderr != "" || strings.Count(stdout, "\n") != 1 || len(server.seen()) != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestAStalledServiceDoesNotHoldACheckPastItsBound(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/review-overrides") {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"checkId":"` + trackedCheckID + `","status":"clean","baseCommit":"0123456789abcdef0123456789abcdef01234567","applied":true,"summary":{"files":1,"newFindings":0},"findings":[],"incomplete":[]}`))
	}))
	defer server.Close()
	defer close(release)
	previous := sharedSyncTimeout
	sharedSyncTimeout = 100_000_000 // 100 ms
	defer func() { sharedSyncTimeout = previous }()
	code, _, stderr := runCLI(t, "check", "--root", repo, "--service", server.URL, "--format", "json", "--verbose")
	if code != 1 || !strings.Contains(stderr, "slopcop: shared review overrides: not read, and none were read before") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

// A request the service asks to have again is kept like one that got no
// answer: the decision is not dropped.
func TestARetryableRefusalIsQueuedNotDropped(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareStatus = http.StatusTooManyRequests })
	if _, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong"); !strings.Contains(stdout, "is not shared with the workspace yet") {
		t.Fatalf("stdout = %q", stdout)
	}
	queued := review.QueuedSharedSends(repo)
	if len(queued) != 1 || queued[0].Kind != review.SendShare || queued[0].RepoURL != sharedRepoURL {
		t.Fatalf("queued = %+v", queued)
	}
	// Nor does the check that sends it again drop it on the same answer.
	checkedReview(t, repo, server)
	if len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatal("a share the service asked to have again was dropped")
	}
	server.set(func(s *sharedService) { s.undoStatus = http.StatusRequestTimeout })
	if _, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--undo", id); !strings.Contains(stdout, "the next `slopcop check` that reviews sends the undo") {
		t.Fatalf("stdout = %q", stdout)
	}
	if queued = review.QueuedSharedSends(repo); len(queued) != 1 || queued[0].Kind != review.SendUndo {
		t.Fatalf("queued = %+v", queued)
	}
	checkedReview(t, repo, server)
	if len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatal("an undo the service asked to have again was dropped")
	}
}

// --local cannot change the reason of an override the workspace shares: the
// next sync would put the workspace's reason back.
func TestLocalRefusesToChangeASharedOverridesReason(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	server.seen()
	code, _, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "only here", "--local")
	if code == 0 || !strings.Contains(stderr, "is shared with the workspace") || len(server.seen()) != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Reason != "wrong" {
		t.Fatalf("entry = %+v", entry)
	}
	// Once a member undid it for the workspace, the clone's copy is its own.
	server.set(func(s *sharedService) { s.list = undoneBy(id) })
	checkedReview(t, repo, server)
	server.seen()
	if code, _, stderr = runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "only here", "--local"); code != 0 || len(server.seen()) != 0 {
		t.Fatalf("after the undo: exit %d, stderr %q", code, stderr)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Reason != "only here" {
		t.Fatalf("entry = %+v", entry)
	}
}

// --local on an override whose share still waits keeps it local: the send
// that waited is dropped with it.
func TestLocalDropsAShareThatWaited(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatal("the first share was not queued")
	}
	if code, _, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "only here", "--local"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if queued := review.QueuedSharedSends(repo); len(queued) != 0 {
		t.Fatalf("queued = %+v", queued)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Reason != "only here" || entry.Shared != nil {
		t.Fatalf("entry = %+v", entry)
	}
	// An undo that waits is still owed to the workspace.
	if err := review.QueueSharedSend(repo, review.SharedSend{Kind: review.SendUndo, Key: id, Service: server.URL, RepoURL: sharedRepoURL, Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "still only here", "--local")
	if queued := review.QueuedSharedSends(repo); len(queued) != 1 || queued[0].Kind != review.SendUndo {
		t.Fatalf("queued = %+v", queued)
	}
}

// A queued share is sent with the reason the override has by then: a reason
// given while signed out is not replaced by the one that waited.
func TestAQueuedShareIsSentWithTheReasonTheOverrideHasNow(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	first := review.QueuedSharedSends(repo)
	token := os.Getenv("SLOPCOP_TOKEN")
	t.Setenv("SLOPCOP_TOKEN", "")
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong, and here is why")
	t.Setenv("SLOPCOP_TOKEN", token)
	// The rewritten send is a new one: dropping the older, as a send of it in
	// flight would, leaves it.
	if len(first) != 1 || review.DropSharedSend(repo, first[0]) != nil {
		t.Fatalf("first = %+v", first)
	}
	if queued := review.QueuedSharedSends(repo); len(queued) != 1 || !strings.Contains(string(queued[0].Body), "wrong, and here is why") {
		t.Fatalf("queued = %+v", queued)
	}
	// A reason changed without the command is still the one sent.
	if _, _, err := review.OverrideFinding(repo, id, "wrong, for a third reason", ""); err != nil {
		t.Fatal(err)
	}
	server.seen()
	server.set(func(s *sharedService) { s.shareStatus = 0 })
	checkedReview(t, repo, server)
	requests := server.seen()
	if len(requests) == 0 || requests[0].method != http.MethodPost || requests[0].body["reason"] != "wrong, for a third reason" {
		t.Fatalf("requests = %+v", requests)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Reason != "wrong, for a third reason" || entry.Shared == nil {
		t.Fatalf("entry = %+v", entry)
	}
}

// A refused update takes the older send that waited with it: sent later, it
// would put back the reason the update replaced.
func TestARefusedUpdateDropsTheOlderSendThatWaited(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	server.set(func(s *sharedService) { s.shareStatus = http.StatusBadGateway })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if len(review.QueuedSharedSends(repo)) != 1 {
		t.Fatal("the first share was not queued")
	}
	server.set(func(s *sharedService) { s.shareStatus = http.StatusUnprocessableEntity })
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong, and here is why")
	if queued := review.QueuedSharedSends(repo); len(queued) != 0 {
		t.Fatalf("queued = %+v", queued)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Reason != "wrong, and here is why" {
		t.Fatalf("entry = %+v", entry)
	}
}

// What `--share --all` shares is what the workspace it runs in lacks: an
// override shared with another workspace is not yet shared with this one.
func TestShareAllIsRelativeToTheWorkspaceItRunsIn(t *testing.T) {
	repo := sharedRepo(t, "release-race")
	server := newSharedService(t)
	checkedReview(t, repo, server)
	id := checkedFindingID(t, repo)
	runCLI(t, "override", "--root", repo, "--service", server.URL, id, "--reason", "wrong")
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Workspace != "" || entry.Shared.RepoURL != sharedRepoURL {
		t.Fatalf("entry = %+v", entry)
	}
	server.seen()
	// Here it is shared already.
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--share", "--all"); code != 0 || !strings.Contains(stdout, "nothing to share") || len(server.seen()) != 0 {
		t.Fatalf("share here: exit %d: %s", code, stdout)
	}
	code, stdout, stderr := runCLI(t, "override", "--root", repo, "--service", server.URL, "--workspace", otherWorkspace, "--share", "--all")
	requests := server.seen()
	if code != 0 || !strings.Contains(stdout, "shared 1 finding override") || len(requests) != 1 || requests[0].workspace != otherWorkspace || requests[0].body["key"] != id {
		t.Fatalf("share there: exit %d: %s%s %+v", code, stdout, stderr, requests)
	}
	if entry := overrideEntry(t, repo, id); entry == nil || entry.Shared == nil || entry.Shared.Workspace != otherWorkspace {
		t.Fatalf("entry = %+v", entry)
	}
	if code, stdout, _ := runCLI(t, "override", "--root", repo, "--service", server.URL, "--workspace", otherWorkspace, "--share", "--all"); code != 0 || !strings.Contains(stdout, "nothing to share") || len(server.seen()) != 0 {
		t.Fatalf("share there again: exit %d: %s", code, stdout)
	}
}
