package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const widgetsURL = "https://github.com/Acme/widgets"

// bothHaveWidgets is an account whose two workspaces both have Acme/widgets.
func bothHaveWidgets() map[string][]string {
	return map[string][]string{personalID: {"Acme/widgets"}, teamID: {"Acme/widgets"}}
}

func TestStatusNamesWorkspacesWhosePullRequestCheckSettingDoesNothing(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID, teamID}}
	server := svc.start(t, "")
	mapTo(t, server.URL, widgetsURL, teamID, "Acme team")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{
		"PR checks:  \"Dave\", not the workspace above",
		"PR also on: \"Acme team\" has Check pull requests on too, which does nothing while \"Dave\", which turned it on first, checks them; `slopcop workspace move <name|id>` keeps it on in one workspace only\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}

	code, stdout, _ = runCLI(t, "status", "--root", repo, "--format", "json", "--service", server.URL)
	var decoded struct {
		Repository struct {
			PullRequestChecksEnabled *bool `json:"pullRequestChecksEnabled"`
		} `json:"repository"`
		OtherWorkspaces []statusElsewhere    `json:"otherWorkspaces"`
		AlsoOn          []statusWorkspaceRef `json:"pullRequestChecksAlsoOn"`
	}
	if err := json.Unmarshal([]byte(stdout), &decoded); code != 0 || err != nil {
		t.Fatalf("json: exit = %d, err = %v\n%s", code, err, stdout)
	}
	if decoded.Repository.PullRequestChecksEnabled == nil || !*decoded.Repository.PullRequestChecksEnabled {
		t.Errorf("repository.pullRequestChecksEnabled = %v, want true", decoded.Repository.PullRequestChecksEnabled)
	}
	if len(decoded.OtherWorkspaces) != 1 || decoded.OtherWorkspaces[0].PullRequestChecksEnabled == nil || !*decoded.OtherWorkspaces[0].PullRequestChecksEnabled {
		t.Errorf("otherWorkspaces = %+v", decoded.OtherWorkspaces)
	}
	if want := []statusWorkspaceRef{{ID: teamID, Name: "Acme team"}}; !slices.Equal(decoded.AlsoOn, want) {
		t.Errorf("pullRequestChecksAlsoOn = %+v, want %+v", decoded.AlsoOn, want)
	}
}

func TestStatusSaysNothingMoreWhenOneWorkspaceHasTheSettingOn(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{teamID}}
	server := svc.start(t, "")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 || strings.Contains(stdout, "PR also on:") || !strings.Contains(stdout, "PR checks:  \"Acme team\"") {
		t.Errorf("exit = %d, stdout = %q, stderr = %s", code, stdout, stderr)
	}
}

func TestStatusSaysWhenNoWorkspaceWithTheSettingOnChecksThePullRequests(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{teamID}, undelivered: true}
	server := svc.start(t, "")

	code, stdout, stderr := runCLI(t, "status", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{"PR checks:  " + pullRequestChecksUndeliveredText + "\n", "PR also on: \"Acme team\"\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	}
}

func TestWorkspaceMoveTurnsTheSettingOnThereThenOffElsewhere(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID}}
	server := svc.start(t, "")

	typedInTurn(t, "y\n", "y\n")
	code, stdout, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 0 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, `Pull requests of Acme/widgets will then be checked in, and billed to, "Acme team", and Check pull requests goes off in "Dave". Move them?`) {
		t.Errorf("stderr = %q", stderr)
	}
	// On in the target first, so the pull requests stay checked throughout.
	want := []settingChange{{teamID, "Acme/widgets", true}, {personalID, "Acme/widgets", false}}
	if !slices.Equal(svc.settings, want) {
		t.Errorf("settings = %+v, want %+v", svc.settings, want)
	}
	if !strings.Contains(stdout, `pull requests of Acme/widgets are now checked in "Acme team"`) {
		t.Errorf("stdout = %q", stdout)
	}
	// The second yes maps the checkout there too.
	if got := mappedID(t, server.URL, widgetsURL); got != teamID {
		t.Errorf("mapping = %q, want %q", got, teamID)
	}

	// Moving again changes nothing.
	svc.settings = nil
	code, stdout, _ = runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 0 || len(svc.settings) != 0 || !strings.Contains(stdout, `already checked in "Acme team"`) {
		t.Errorf("again: exit = %d, settings = %+v, stdout = %q", code, svc.settings, stdout)
	}
}

func TestOnlyAPersonAtATerminalMovesPullRequestChecks(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID}}
	server := svc.start(t, "")

	pipedStdin(t, "y\n")
	code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, "must be confirmed at a terminal") || len(svc.settings) != 0 {
		t.Errorf("exit = %d, settings = %+v, stderr = %q", code, svc.settings, stderr)
	}
	typedInTurn(t, "n\n")
	code, _, stderr = runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, "nothing was moved") || len(svc.settings) != 0 {
		t.Errorf("a no: exit = %d, settings = %+v, stderr = %q", code, svc.settings, stderr)
	}
}

func TestWorkspaceMoveSaysWhenAnotherWorkspaceStillChecksThePullRequests(t *testing.T) {
	for _, test := range []struct {
		name      string
		on        []string
		refusals  map[string]string
		wantError []string
	}{
		{
			name: "a workspace the account is not in turned it on first",
			on:   []string{strangerID, personalID},
			wantError: []string{
				`Check pull requests is on in "Acme team", but pull requests of Acme/widgets are still checked in "Globex"`,
				"only that workspace's managers can turn it off",
			},
		},
		{
			name:     "the workspace that checks them refuses",
			on:       []string{personalID},
			refusals: map[string]string{personalID: "manager_required"},
			wantError: []string{
				`Check pull requests could not be turned off in "Dave": Refused. Ask a manager.`,
				`pull requests of Acme/widgets are still checked in "Dave", which turned it on first`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, widgetsURL+".git")
			svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: test.on, settingRefusals: test.refusals}
			server := svc.start(t, "")

			typedInTurn(t, "y\n", "y\n")
			code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			for _, want := range test.wantError {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want %q", stderr, want)
				}
			}
			// It is not moved, so the checkout is not offered a mapping.
			if got := mappedID(t, server.URL, widgetsURL); got != "" {
				t.Errorf("mapping = %q, want none", got)
			}
		})
	}
}

func TestWorkspaceMoveChangesNothingWhenTheTargetRefuses(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{
		repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID},
		settingRefusals: map[string]string{teamID: "repository_not_reachable"},
	}
	server := svc.start(t, "")

	typedInTurn(t, "y\n")
	code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, "Refused.") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
	if want := []settingChange{{teamID, "Acme/widgets", true}}; !slices.Equal(svc.settings, want) {
		t.Errorf("settings = %+v, want only the refused change %+v", svc.settings, want)
	}
}

func TestWorkspaceMoveRefusesBeforeAskingWhenItCannot(t *testing.T) {
	for _, test := range []struct {
		name         string
		repositories map[string][]string
		on           []string
		origin       string
		want         string
	}{
		{
			name:         "the target lacks the repository",
			repositories: map[string][]string{personalID: {"Acme/widgets"}},
			on:           []string{personalID},
			origin:       widgetsURL + ".git",
			want:         "Acme/widgets is not added to \"Acme team\" yet; run `slopcop enable -w \"Acme team\"` in the checkout first",
		},
		{
			name:         "the service does not say",
			repositories: bothHaveWidgets(),
			origin:       widgetsURL + ".git",
			want:         "this SlopCop service cannot change Check pull requests from the CLI yet",
		},
		{
			name:   "not on GitHub",
			origin: "https://gitlab.com/Acme/widgets.git",
			want:   "SlopCop checks pull requests on GitHub only",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateUserConfig(t)
			repo := newRepo(t, test.origin)
			svc := &mapService{repositories: test.repositories, pullRequestsOn: test.on}
			server := svc.start(t, "")

			typedInTurn(t, "y\n")
			code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
			if code == 0 || !strings.Contains(stderr, test.want) || len(svc.settings) != 0 {
				t.Errorf("exit = %d, settings = %+v, stderr = %q, want %q", code, svc.settings, stderr, test.want)
			}
		})
	}
}

func TestWorkspaceMoveTurnsTheSettingOnAgainWhereItIsOnAlready(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	// The target turned it on after the workspace that checks the pull
	// requests: turning it on again has the service check that the target
	// can deliver them before the other goes off.
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID, teamID}}
	server := svc.start(t, "")

	typedInTurn(t, "y\n", "n\n")
	code, stdout, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 0 || !strings.Contains(stdout, `now checked in "Acme team"`) {
		t.Fatalf("exit = %d, stdout = %q, stderr = %s", code, stdout, stderr)
	}
	if want := []settingChange{{teamID, "Acme/widgets", true}, {personalID, "Acme/widgets", false}}; !slices.Equal(svc.settings, want) {
		t.Errorf("settings = %+v, want %+v", svc.settings, want)
	}
	// A no to the mapping leaves the checkout unmapped.
	if got := mappedID(t, server.URL, widgetsURL); got != "" {
		t.Errorf("mapping = %q, want none", got)
	}
}

func TestWorkspaceMoveRefusesATargetThatDoesNotCheckTheRepository(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{personalID}, disabled: map[string]bool{teamID: true}}
	server := svc.start(t, "")

	typedInTurn(t, "y\n")
	code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code == 0 || !strings.Contains(stderr, `Acme/widgets is disabled in "Acme team", so its pull requests would not be checked there`) || len(svc.settings) != 0 {
		t.Errorf("exit = %d, settings = %+v, stderr = %q", code, svc.settings, stderr)
	}
}

func TestWorkspaceMoveIsNotFinishedWhileAnotherWorkspaceKeepsTheSettingOn(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	// The target checks the pull requests already, but the other workspace
	// refuses to turn its setting off, so it would take over again.
	svc := &mapService{
		repositories: bothHaveWidgets(), pullRequestsOn: []string{teamID, personalID},
		settingRefusals: map[string]string{personalID: "manager_required"},
	}
	server := svc.start(t, "")

	typedInTurn(t, "y\n", "y\n")
	code, _, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stderr, `could not be turned off in "Dave"`) ||
		!strings.Contains(stderr, `checks the pull requests of Acme/widgets again if "Acme team" turns its setting off`) {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
	if got := mappedID(t, server.URL, widgetsURL); got != "" {
		t.Errorf("mapping = %q, want none for an unfinished move", got)
	}
}

func TestWorkspaceMoveSaysWhichWorkspacesItCouldNotAsk(t *testing.T) {
	isolateUserConfig(t)
	repo := newRepo(t, widgetsURL+".git")
	whoami := strings.Replace(whoamiBody, `"workspaces": [`,
		`"workspaces": [{"id": "`+goneID+`", "name": "Old team", "kind": "team", "role": "member", "current": false}, `, 1)
	if whoami == whoamiBody {
		t.Fatal("the test account has no workspaces list to add to")
	}
	svc := &mapService{repositories: bothHaveWidgets(), pullRequestsOn: []string{teamID}, whoami: whoami}
	server := svc.start(t, "")

	// The target checks the pull requests and no workspace it could ask has
	// the setting on, but one it could not ask may.
	code, stdout, stderr := runCLI(t, "workspace", "move", "Acme team", "--root", repo, "--service", server.URL)
	if code != 2 || !strings.Contains(stdout, `already checked in "Acme team"`) ||
		!strings.Contains(stderr, `could not ask "Old team" whether it has Check pull requests on for Acme/widgets`) || len(svc.settings) != 0 {
		t.Errorf("exit = %d, settings = %+v, stdout = %q, stderr = %q", code, svc.settings, stdout, stderr)
	}
}
