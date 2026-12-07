package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BrokkAi/slopcop/internal/attribution"
	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// A workspace shares its members' review finding overrides unless an owner
// or manager turned that off. This file is the CLI's side of the three
// requests: `slopcop override <rv-id>` shares the override it made, `--undo`
// undoes a shared one for the workspace, and a check that reviews reads the
// repository's shared overrides first. All three are best-effort: none can
// fail a command, change its exit code, or hold it up past its bound.
//
// What is sent is the override the user made and nothing else: the finding's
// id, place and prose with code blocks and long inline code stripped, the reason, and fingerprints of the
// cited lines. The prompt, the diff, the intent and the reviewers' replies
// are never sent. A check sends only the repository URL, and the overrides
// an earlier command could not deliver.

// sharedSyncTimeout bounds everything a check does about shared overrides
// before its review: the queued sends and the read. A variable so a test of
// a stalled service need not wait it out.
var sharedSyncTimeout = 2 * time.Second

// sharePublishTimeout bounds `slopcop override --share`, which exists only
// to send and may send many.
const sharePublishTimeout = 30 * time.Second

// maxSyncedOverrides is the most shared overrides the service lists.
const maxSyncedOverrides = 500

// harnessPattern is the shape of a harness name the service takes.
var harnessPattern = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// lineFingerprintPattern is the shape of a line fingerprint.
var lineFingerprintPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

// sharedTarget is where a checkout's shared overrides live: a best-effort
// client for the service, in the workspace a check of the checkout runs in,
// and the repository's canonical URL.
type sharedTarget struct {
	client  *service.Client
	repoURL string
}

// place is the target as the clone records it on what it shares and syncs.
func (t sharedTarget) place() review.SharedPlace {
	return review.SharedPlace{Service: t.client.BaseURL, Workspace: t.client.Workspace, RepoURL: t.repoURL}
}

// sharedOverridesTarget resolves the service, workspace and repository the
// way a check does. why says what is missing when ok is false: no usable
// remote, no login, or a workspace that could not be resolved. Then nothing
// is sent and the overrides stay the clone's.
func sharedOverridesTarget(ctx context.Context, cfg config.Config, serviceFlag, version, workspace, repoRoot string, timeout time.Duration) (target sharedTarget, why string, ok bool) {
	origin, err := gitx.OriginURL(repoRoot)
	if err != nil {
		return target, "the checkout has no origin remote", false
	}
	repoURL, err := gitx.CanonicalRepoURL(origin)
	if err != nil || localRepository(repoURL).State == statusUnsupported {
		return target, "the origin remote is not a repository the service checks", false
	}
	serviceURL := resolveServiceURL(cfg, serviceFlag)
	token := resolveToken(cfg, serviceURL)
	if token == "" {
		return target, "not signed in", false
	}
	client, err := service.New(serviceURL, token, "slopcop/"+version, timeout)
	if err != nil {
		return target, err.Error(), false
	}
	client = client.BestEffort(timeout)
	if err = useWorkspace(ctx, client, chooseWorkspace(workspace, cfg, serviceURL, repoURL)); err != nil {
		return target, workspaceUnresolved + ": " + err.Error(), false
	}
	// The refusal text of a stale mapping is for a command that prints it.
	client.WorkspaceRefusal = nil
	return sharedTarget{client: client, repoURL: repoURL}, "", true
}

// workspaceUnresolved starts the reason a target has no workspace.
const workspaceUnresolved = "the workspace could not be resolved"

// overrideActor says who is running the command: an agent, with its harness,
// when one is detected in the environment, else a person.
func overrideActor(repoRoot string) service.ReviewOverrideActor {
	detected := attribution.Detect(repoRoot)
	if detected == nil {
		return service.ReviewOverrideActor{Kind: service.ReviewOverrideActorPerson}
	}
	actor := service.ReviewOverrideActor{Kind: service.ReviewOverrideActorAgent}
	if harnessPattern.MatchString(detected.Harness) {
		actor.Harness = detected.Harness
	}
	return actor
}

// cliVersionSent is the version as the review override routes take it.
func cliVersionSent(version string) string {
	return cutTo(version, 64)
}

// shareRequest is the body that shares override o. ok is false for a finding
// that cites no safe relative path and line range: its text never leaves the
// machine.
func shareRequest(repoRoot, repoURL, version string, o review.FindingOverride) (request service.ShareReviewOverrideRequest, ok bool) {
	path, start, end, title, message, ok := review.SharedFinding(o.Finding)
	reason := review.SharedReason(o.Reason)
	if !ok || reason == "" {
		return request, false
	}
	prints := o.LineFingerprints
	if len(prints) == 0 {
		prints = review.LineFingerprints(repoRoot, o.Finding)
	}
	request = service.ShareReviewOverrideRequest{
		RepoURL: repoURL,
		Key:     o.ID,
		Finding: service.ReviewOverrideFinding{
			Priority: o.Finding.Priority, Path: path, StartLine: start, EndLine: end,
			Title: title, Message: message, Category: o.Finding.Category,
		},
		Reason:           reason,
		LineFingerprints: prints[:min(len(prints), review.MaxLineFingerprints)],
		CLIVersion:       cliVersionSent(version),
		Actor:            overrideActor(repoRoot),
	}
	if checkID := review.ReportingCheckID(repoRoot, o.ID); uuidPattern.MatchString(checkID) {
		request.CheckID = checkID
	}
	return request, true
}

// refused reports whether the service answered that it will not take the
// request. Such a send is dropped; any other failure may be the network's,
// and the send is kept for later. So is one the service asks to have again:
// a request that timed out, or came too soon after others.
func refused(err error) bool {
	var answered *service.Error
	if !errors.As(err, &answered) || answered.StatusCode < 400 || answered.StatusCode >= 500 {
		return false
	}
	return answered.StatusCode != http.StatusRequestTimeout && answered.StatusCode != http.StatusTooManyRequests
}

// sharedBlock is what the clone records about an override the service says
// the workspace has: the service's own account of it, else what was sent.
func sharedBlock(answer *service.ReviewOverride, sent service.ReviewOverrideActor, checkID, version string) review.SharedOverride {
	block := review.SharedOverride{
		Origin:     review.OriginLocal,
		Actor:      review.OverrideActor{Kind: sent.Kind, Harness: sent.Harness},
		CreatedAt:  time.Now().UTC(),
		CheckID:    checkID,
		CLIVersion: version,
	}
	if answer == nil {
		return block
	}
	if at, err := time.Parse(time.RFC3339, answer.CreatedAt); err == nil {
		block.CreatedAt = at.UTC()
	}
	block.CreatedBy = overrideAuthor(answer.CreatedBy)
	if answer.Actor.Kind != "" {
		block.Actor = review.OverrideActor{Kind: answer.Actor.Kind, Harness: answer.Actor.Harness}
	}
	return block
}

func overrideAuthor(account *service.ReviewOverrideAccount) *review.OverrideAuthor {
	if account == nil || account.Username == "" && account.DisplayName == "" {
		return nil
	}
	return &review.OverrideAuthor{Username: cutTo(account.Username, maxAuthorChars), DisplayName: cutTo(account.DisplayName, maxAuthorChars)}
}

// maxAuthorChars bounds an account name kept from the service's answer.
const maxAuthorChars = 100

func cutTo(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > limit {
		return string([]rune(text)[:limit])
	}
	return text
}

// The outcomes of sharing one override.
const (
	shareSent    = "shared"
	shareOff     = "off"
	shareQueued  = "queued"
	shareDropped = "dropped"
	shareUncited = "uncited"
	shareFull    = "full"
)

// shareOverride sends one of the clone's overrides to the workspace and
// records the answer on it. A send that got no answer is queued for the next
// check. err is the service's refusal, for the caller that reports it.
func shareOverride(ctx context.Context, target sharedTarget, repoRoot, version string, o review.FindingOverride) (outcome string, err error) {
	request, ok := shareRequest(repoRoot, target.repoURL, version, o)
	if !ok {
		return shareUncited, nil
	}
	answer, err := target.client.ShareReviewOverride(ctx, request)
	switch {
	case refused(err):
		// An older send about this override must not follow and put back
		// the reason this command replaced.
		_, _ = review.DropSharedSends(repoRoot, target.place(), o.ID)
		return shareDropped, err
	case err != nil:
		body, encodeErr := json.Marshal(request)
		if encodeErr != nil {
			return shareDropped, nil
		}
		if queueErr := review.QueueSharedSend(repoRoot, review.SharedSend{
			Kind: review.SendShare, Key: o.ID, Service: target.client.BaseURL, Workspace: target.client.Workspace, RepoURL: target.repoURL, Body: body,
		}); queueErr != nil {
			return shareDropped, nil
		}
		return shareQueued, nil
	}
	// This answer is the workspace's latest word on the override, so an older
	// send to it that still waits must not follow.
	_, _ = review.DropSharedSends(repoRoot, target.place(), o.ID)
	switch answer.Status {
	case service.ReviewOverrideShared, service.ReviewOverrideUpdated:
		markShared(repoRoot, target.place(), answer.Override, request)
		return shareSent, nil
	case service.ReviewOverrideOff:
		return shareOff, nil
	case service.ReviewOverrideFull:
		return shareFull, nil
	}
	return shareDropped, nil
}

// markShared records on the clone's override that the workspace at place
// has it, and takes it out of the undone ones of the list kept for place: a
// check that cannot read the list must not mark it undone again.
func markShared(repoRoot string, place review.SharedPlace, answer *service.ReviewOverride, sent service.ShareReviewOverrideRequest) {
	block := sharedBlock(answer, sent.Actor, sent.CheckID, sent.CLIVersion)
	block.SharedPlace = place
	_, _ = review.MarkOverrideShared(repoRoot, sent.Key, block, sent.LineFingerprints)
	_ = review.ForgetCachedOverride(repoRoot, place, sent.Key, false)
}

// sharedLine says, after an override, what became of sharing it. "" says
// nothing: no login or remote, or a refusal, which must add no noise.
func sharedLine(ctx context.Context, target sharedTarget, repoRoot, outcome string) string {
	switch outcome {
	case shareSent:
		name := repositoryName(target.repoURL)
		if !review.FirstSharedOverride(repoRoot) {
			return fmt.Sprintf("slopcop: the override is shared with the workspace: its later reviews of %s leave the finding out too. Pass --local to keep an override in this clone.", name)
		}
		return fmt.Sprintf("slopcop: the override is shared with %s: every member's later reviews of %s leave the finding out too, and `slopcop override --list` names who overrode what. Pass --local to keep an override in this clone; an owner or manager can turn sharing off in the workspace's settings.",
			sharedWorkspaceName(ctx, target.client), name)
	case shareOff:
		return "slopcop: the override stays in this clone: the workspace does not share review overrides. An owner or manager can turn on shared review overrides in the workspace's settings."
	case shareQueued:
		return "slopcop: the service did not answer, so the override is not shared with the workspace yet; the next `slopcop check` that reviews sends it."
	case shareFull:
		return "slopcop: the override stays in this clone: the workspace already shares as many overrides of this repository as a review reads. Undo ones that no longer apply (`slopcop override --list`, then `--undo <id>`), then run `slopcop override --share <id>`."
	case shareUncited:
		return "slopcop: the override stays in this clone: the finding cites no file and line range, so it is not shared with the workspace."
	case shareDropped:
		return "slopcop: the override stays in this clone: the service did not take it for the workspace. `slopcop override --share <id>` tries again."
	}
	return ""
}

// sharedWorkspaceName names the workspace the client's requests run in, for
// the first notice about sharing: "your workspace" when it cannot be asked.
func sharedWorkspaceName(ctx context.Context, client *service.Client) string {
	whoami, err := client.Whoami(ctx)
	if err != nil {
		return workspaceName("", false)
	}
	name := whoami.Workspace.Name
	if client.Workspace != "" {
		name = ""
		for _, workspace := range whoami.Workspaces {
			if strings.EqualFold(workspace.ID, client.Workspace) {
				name = workspace.Name
			}
		}
	}
	return "workspace " + workspaceName(report.Printable(name), name != "")
}

// shareAfterOverride shares the override just made, within ctx, and says
// what happened in one line. Nothing here changes the command's result.
func shareAfterOverride(ctx context.Context, out io.Writer, opts *overrideOptions, serviceFlag, version, repoRoot, id string) {
	overrides, err := review.LoadFindingOverrides(repoRoot)
	if err != nil {
		return
	}
	var made *review.FindingOverride
	for i := range overrides {
		if overrides[i].ID == id {
			made = &overrides[i]
		}
	}
	if made == nil {
		return
	}
	cfg, err := config.Load()
	if err != nil {
		return
	}
	// Without a login or a remote there is no workspace to share with, and
	// nothing to say about sharing.
	target, why, ok := sharedOverridesTarget(ctx, cfg, serviceFlag, version, opts.workspace, repoRoot, reviewReportTimeout)
	if !ok {
		// A workspace that could not be asked for is the one failure with a
		// login and a remote: the override was meant to be shared and is not.
		if strings.HasPrefix(why, workspaceUnresolved) {
			fmt.Fprintf(out, "slopcop: the override stays in this clone for now: %s. `slopcop override --share %s` shares it later.\n", report.Printable(why), id)
		}
		// A share of it that still waits is sent later with this command's
		// reason, and as made by who ran this command.
		reason, actor := review.SharedReason(made.Reason), overrideActor(repoRoot)
		_ = review.RewriteSharedShares(repoRoot, id, func(body []byte) []byte {
			var request service.ShareReviewOverrideRequest
			if reason == "" || json.Unmarshal(body, &request) != nil {
				return body
			}
			request.Reason, request.Actor = reason, actor
			if rewritten, err := json.Marshal(request); err == nil {
				return rewritten
			}
			return body
		})
		return
	}
	outcome, _ := shareOverride(ctx, target, repoRoot, version, *made)
	if line := sharedLine(ctx, target, repoRoot, outcome); line != "" {
		fmt.Fprintln(out, line)
	}
}

// publishOverrides is `slopcop override --share`: it shares one override of
// the clone, or with all every one of the clone's own that the workspace the
// command runs in does not have yet: one never shared, and one shared only
// with another workspace, service or repository. An override a member undid
// for this workspace is shared again only by its id.
func publishOverrides(ctx context.Context, out io.Writer, opts *overrideOptions, serviceFlag, version, repoRoot, id string) error {
	overrides, err := review.LoadFindingOverrides(repoRoot)
	if err != nil {
		return err
	}
	if id != "" && !slices.ContainsFunc(overrides, func(o review.FindingOverride) bool { return o.ID == id }) {
		return fmt.Errorf("review finding %s is not overridden in this clone; `slopcop override --list` lists the overrides", id)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sharePublishTimeout)
	defer cancel()
	// What the workspace lacks depends on which workspace it is.
	target, why, ok := sharedOverridesTarget(ctx, cfg, serviceFlag, version, opts.workspace, repoRoot, reviewReportTimeout)
	if !ok {
		return fmt.Errorf("nothing was shared: %s", why)
	}
	var chosen []review.FindingOverride
	for _, o := range overrides {
		switch {
		case id != "" && o.ID == id:
			chosen = append(chosen, o)
		case id == "" && notSharedAt(o, target.place()):
			chosen = append(chosen, o)
		}
	}
	if len(chosen) == 0 {
		fmt.Fprintln(out, "slopcop: nothing to share: the workspace has every finding override of this clone, or a member undid it there (share that one again with `slopcop override --share <rv-id>`)")
		return nil
	}
	var refusal error
	counts := map[string]int{}
	for _, o := range chosen {
		outcome, err := shareOverride(ctx, target, repoRoot, version, o)
		counts[outcome]++
		if err != nil && refusal == nil {
			refusal = err
		}
		if outcome == shareOff || outcome == shareFull {
			// The workspace's answer is the same for the rest.
			break
		}
	}
	if counts[shareSent] > 0 {
		review.FirstSharedOverride(repoRoot)
		fmt.Fprintf(out, "slopcop: shared %s with the workspace: its later reviews of %s leave them out too\n", countNoun(counts[shareSent], "finding override"), repositoryName(target.repoURL))
	}
	if counts[shareOff] > 0 {
		fmt.Fprintln(out, "slopcop: nothing more was shared: the workspace does not share review overrides. An owner or manager can turn on shared review overrides in the workspace's settings.")
	}
	if counts[shareFull] > 0 {
		fmt.Fprintln(out, "slopcop: nothing more was shared: the workspace already shares as many overrides of this repository as a review reads. Undo ones that no longer apply, then share again.")
	}
	if n := counts[shareUncited]; n > 0 {
		fmt.Fprintf(out, "slopcop: %s in this clone: a finding that cites no file and line range is not shared\n", staysNoun(n))
	}
	if n := counts[shareQueued]; n > 0 {
		fmt.Fprintf(out, "slopcop: the service did not answer for %s; the next `slopcop check` that reviews sends what is left\n", countNoun(n, "finding override"))
	}
	if refusal != nil {
		return fmt.Errorf("the service refused %s: %w", countNoun(counts[shareDropped], "finding override"), refusal)
	}
	return nil
}

// notSharedAt reports whether the override is the clone's own and the
// workspace at place does not have it as far as the clone knows. One that
// was shared before places were recorded counts as shared here.
func notSharedAt(o review.FindingOverride, place review.SharedPlace) bool {
	if o.Shared == nil {
		return true
	}
	return o.Shared.Origin == review.OriginLocal && o.Shared.Service != "" && o.Shared.SharedPlace != place
}

func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func staysNoun(n int) string {
	if n == 1 {
		return "1 finding override stays"
	}
	return fmt.Sprintf("%d finding overrides stay", n)
}

// undoShared undoes for the workspace an override the clone just removed,
// when the workspace has it or may have it, and says so. It may have it
// without the clone knowing: a share that got no answer can still have
// arrived, so its undo is sent, or queued in its place, and never dropped.
func undoShared(ctx context.Context, out io.Writer, opts *overrideOptions, serviceFlag, version, repoRoot string, removed review.FindingOverride) {
	var waiting []review.SharedSend
	for _, send := range review.QueuedSharedSends(repoRoot) {
		if send.Key == removed.ID && send.Kind == review.SendShare {
			waiting = append(waiting, send)
		}
	}
	// A member already undid for the workspace one that is marked undone.
	shared := removed.Shared != nil && !removed.Shared.Undone
	if !shared && len(waiting) == 0 {
		return
	}
	actor := overrideActor(repoRoot)
	undoOf := func(repoURL string) service.UndoReviewOverrideRequest {
		return service.UndoReviewOverrideRequest{RepoURL: repoURL, Key: removed.ID, CLIVersion: cliVersionSent(version), Actor: &actor}
	}
	// queue keeps an undo for the next check that syncs with the place. It
	// replaces a share of the override that waits for the same workspace.
	queue := func(place review.SharedPlace) bool {
		body, err := json.Marshal(undoOf(place.RepoURL))
		if err != nil || place.Service == "" || place.RepoURL == "" {
			return false
		}
		// The list kept for the place must not bring the override back.
		_ = review.ForgetCachedOverride(repoRoot, place, removed.ID, true)
		return review.QueueSharedSend(repoRoot, review.SharedSend{
			Kind: review.SendUndo, Key: removed.ID, Service: place.Service, Workspace: place.Workspace, RepoURL: place.RepoURL, Body: body,
		}) == nil
	}
	// places are where the workspace has the override or may have it: where
	// the clone recorded it shared, and where a share still waits to go.
	var places []review.SharedPlace
	if shared && removed.Shared.Service != "" {
		places = append(places, removed.Shared.SharedPlace)
	}
	for _, send := range waiting {
		if place := send.Place(); !slices.Contains(places, place) {
			places = append(places, place)
		}
	}
	queueAll := func() (all bool) {
		all = true
		for _, place := range places {
			all = queue(place) && all
		}
		return all
	}
	cfg, err := config.Load()
	if err != nil {
		return
	}
	target, why, ok := sharedOverridesTarget(ctx, cfg, serviceFlag, version, opts.workspace, repoRoot, reviewReportTimeout)
	if !ok {
		// The command cannot reach the workspace now, so the undo waits for
		// a check that can, addressed to where the override was shared.
		if len(places) > 0 && queueAll() {
			if shared {
				fmt.Fprintf(out, "slopcop: the workspace was not told (%s), so the override is not undone for it yet; the next `slopcop check` that reviews sends the undo.\n", why)
			}
			return
		}
		if shared {
			fmt.Fprintf(out, "slopcop: the workspace was not told (%s) and still shares the override: the next `slopcop check` that reviews brings it back into this clone, and `slopcop override --undo %s` then undoes it for the workspace.\n", why, removed.ID)
		}
		return
	}
	here := target.place()
	// The command's own workspace is told of an override that is shared,
	// wherever the clone recorded it: shared with one workspace and then
	// another, it carries only the later place.
	if shared && !slices.Contains(places, here) {
		places = append(places, here)
	}
	const (
		undoUndone = iota
		undoNotShared
		undoQueued
		undoRefused
		undoLost
	)
	// tell sends the undo to one place and keeps it for later when it gets
	// no answer. Another service takes another login, so its undo waits for
	// a check that runs there.
	tell := func(place review.SharedPlace) int {
		if place.Service != here.Service {
			if queue(place) {
				return undoQueued
			}
			return undoLost
		}
		client := *target.client
		client.Workspace = place.Workspace
		status, err := client.UndoReviewOverride(ctx, undoOf(place.RepoURL))
		switch {
		case refused(err):
			// The service takes nothing about the override from this
			// login, so a share that waited would be refused too.
			_, _ = review.DropSharedSends(repoRoot, place, removed.ID)
			return undoRefused
		case err != nil:
			if queue(place) {
				return undoQueued
			}
			return undoLost
		}
		_, _ = review.DropSharedSends(repoRoot, place, removed.ID)
		_ = review.ForgetCachedOverride(repoRoot, place, removed.ID, true)
		if status == service.ReviewOverrideUndone {
			return undoUndone
		}
		return undoNotShared
	}
	if len(places) == 1 && places[0] == here {
		switch tell(here) {
		case undoRefused:
			if shared {
				fmt.Fprintln(out, "slopcop: the service refused the undo, so the override is still shared with the workspace and a later check here may bring it back.")
			}
		case undoQueued:
			fmt.Fprintln(out, "slopcop: the service did not answer, so the override is not undone for the workspace yet; the next `slopcop check` that reviews sends the undo.")
		case undoUndone:
			fmt.Fprintln(out, "slopcop: the override was shared, so it is undone for the workspace: every member's later reviews may report the finding again.")
		}
		return
	}
	// More than one place, or another than the command's: each is told, and
	// the lines name them.
	named := map[int][]string{}
	for _, place := range places {
		outcome := tell(place)
		named[outcome] = append(named[outcome], placeName(place, here))
	}
	if !shared {
		// Only shares that may never have arrived: nothing to say.
		return
	}
	if told := slices.Concat(named[undoUndone], named[undoNotShared]); len(told) > 0 {
		line := "slopcop: the undo was sent to " + joinNames(told)
		if undone := named[undoUndone]; len(undone) > 0 {
			line += ": the override was shared with " + joinNames(undone) + ", where every member's later reviews may report the finding again"
		}
		fmt.Fprintln(out, line+".")
	}
	if waits := named[undoQueued]; len(waits) > 0 {
		fmt.Fprintf(out, "slopcop: the undo for %s got no answer, so the override is not undone there yet; the next `slopcop check` that reviews sends it.\n", joinNames(waits))
	}
	if refusals := named[undoRefused]; len(refusals) > 0 {
		fmt.Fprintf(out, "slopcop: the service refused the undo for %s, so the override is still shared there.\n", joinNames(refusals))
	}
}

// placeName names a place an undo went to, as far as it differs from here,
// the place the command runs in.
func placeName(place, here review.SharedPlace) string {
	name := "the login's workspace"
	if place.Workspace != "" {
		name = "workspace " + report.Printable(place.Workspace)
	}
	if place.RepoURL != here.RepoURL {
		name += " (" + report.Printable(repositoryName(place.RepoURL)) + ")"
	}
	if place.Service != here.Service {
		name += " at " + report.Printable(place.Service)
	}
	return name
}

func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// flushSharedSends sends again what earlier commands could not deliver to
// the target's service, oldest first, and stops at the first send that still
// gets no answer.
func flushSharedSends(ctx context.Context, target sharedTarget, repoRoot string) {
	for _, send := range review.QueuedSharedSends(repoRoot) {
		if send.Service != target.client.BaseURL {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		client := *target.client
		client.Workspace = send.Workspace
		body := send.Body
		if send.Kind == review.SendShare {
			body = withCurrentReason(repoRoot, send)
		}
		answer, err := client.PostReviewOverride(ctx, send.Kind == review.SendUndo, body)
		if err != nil && !refused(err) {
			return
		}
		_ = review.DropSharedSend(repoRoot, send)
		if err != nil {
			continue
		}
		switch {
		case send.Kind == review.SendUndo:
			_ = review.ForgetCachedOverride(repoRoot, send.Place(), send.Key, true)
		case answer.Status == service.ReviewOverrideShared || answer.Status == service.ReviewOverrideUpdated:
			var sent service.ShareReviewOverrideRequest
			_ = json.Unmarshal(body, &sent)
			sent.Key = send.Key
			markShared(repoRoot, send.Place(), answer.Override, sent)
		}
	}
}

// withCurrentReason is a queued share's body with the reason the clone's
// override has now: a reason given since, by a command that could not send
// it, is the one that stands. Anything that cannot be read leaves the body
// as it was queued.
func withCurrentReason(repoRoot string, send review.SharedSend) []byte {
	overrides, err := review.LoadFindingOverrides(repoRoot)
	if err != nil {
		return send.Body
	}
	for _, o := range overrides {
		reason := review.SharedReason(o.Reason)
		if o.ID != send.Key || reason == "" {
			continue
		}
		var request service.ShareReviewOverrideRequest
		if json.Unmarshal(send.Body, &request) != nil || request.Reason == reason {
			return send.Body
		}
		request.Reason = reason
		if body, err := json.Marshal(request); err == nil {
			return body
		}
	}
	return send.Body
}

// withoutQueuedUndos is the list without the overrides whose undo still
// waits to reach the place: the user undid them, so the workspace's copy
// must not come back into the clone before the workspace hears of it.
func withoutQueuedUndos(repoRoot string, place review.SharedPlace, list review.SharedList) review.SharedList {
	for _, send := range review.QueuedSharedSends(repoRoot) {
		if send.Kind != review.SendUndo || send.Place() != place {
			continue
		}
		list.Overrides = slices.DeleteFunc(slices.Clone(list.Overrides), func(o review.FindingOverride) bool { return o.ID == send.Key })
	}
	return list
}

// syncedOverride is a shared override as the clone keeps it, or ok false for
// one whose answer the clone cannot use. Its text is a member's and passed
// through the service, so it is filtered and bounded again as when sent.
func syncedOverride(shared service.ReviewOverride) (o review.FindingOverride, ok bool) {
	if !review.IsFindingID(shared.Key) {
		return o, false
	}
	start, end := shared.Finding.StartLine, shared.Finding.EndLine
	finding := review.Finding{
		ID: shared.Key, Priority: shared.Finding.Priority, Path: shared.Finding.Path,
		StartLine: &start, EndLine: &end, Title: shared.Finding.Title, Message: shared.Finding.Message,
	}
	path, _, _, title, message, cited := review.SharedFinding(finding)
	reason := review.SharedReason(shared.Reason)
	if !cited || reason == "" {
		return o, false
	}
	finding.Path, finding.Title, finding.Message = path, title, message
	if !priorityPattern.MatchString(finding.Priority) {
		finding.Priority = ""
	}
	block := sharedBlock(&shared, shared.Actor, "", cliVersionSent(shared.CLIVersion))
	block.Origin = review.OriginSynced
	// A time the clone cannot read stays unset, so the same answer merges
	// to the same entry at every sync.
	if _, err := time.Parse(time.RFC3339, shared.CreatedAt); err != nil {
		block.CreatedAt = time.Time{}
	}
	if block.Actor.Kind != service.ReviewOverrideActorAgent {
		block.Actor = review.OverrideActor{Kind: service.ReviewOverrideActorPerson}
	} else if !harnessPattern.MatchString(block.Actor.Harness) {
		block.Actor.Harness = ""
	}
	if uuidPattern.MatchString(shared.CheckID) {
		block.CheckID = shared.CheckID
	}
	o = review.FindingOverride{ID: shared.Key, Finding: finding, Reason: reason, OverriddenAt: block.CreatedAt, Shared: &block}
	for _, print := range shared.LineFingerprints {
		if lineFingerprintPattern.MatchString(print) && len(o.LineFingerprints) < review.MaxLineFingerprints {
			o.LineFingerprints = append(o.LineFingerprints, print)
		}
	}
	return o, true
}

// priorityPattern is a reviewer's priority tag.
var priorityPattern = regexp.MustCompile(`^P[0-3]$`)

// sharedList is the service's answer as the clone merges it.
func sharedList(answer service.ReviewOverrideList) review.SharedList {
	list := review.SharedList{Sharing: answer.Sharing == service.ReviewOverrideSharingOn}
	if !list.Sharing {
		return list
	}
	for _, shared := range answer.Overrides[:min(len(answer.Overrides), maxSyncedOverrides)] {
		if o, ok := syncedOverride(shared); ok {
			list.Overrides = append(list.Overrides, o)
		}
	}
	for _, undone := range answer.Undone {
		if !review.IsFindingID(undone.Key) {
			continue
		}
		at, _ := time.Parse(time.RFC3339, undone.UndoneAt)
		list.Undone = append(list.Undone, review.SharedUndone{Key: undone.Key, By: overrideAuthor(undone.UndoneBy), At: at.UTC()})
	}
	return list
}

// syncSharedOverrides brings the workspace's shared overrides of the
// repository into the clone before a review: it first sends what earlier
// commands could not, then reads the list and merges it. When the service
// cannot be reached the list last read stands. All of it ends within
// sharedSyncTimeout, and no outcome is the check's: errOut hears of a
// failure only under verbose.
func syncSharedOverrides(ctx context.Context, errOut io.Writer, verbose bool, cfg config.Config, serviceFlag, version, workspace, repoRoot string) {
	note := func(format string, args ...any) {
		if verbose {
			fmt.Fprintf(errOut, "slopcop: shared review overrides: "+format+"\n", args...)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, sharedSyncTimeout)
	defer cancel()
	target, why, ok := sharedOverridesTarget(ctx, cfg, serviceFlag, version, workspace, repoRoot, sharedSyncTimeout)
	if !ok {
		note("not read: %s", why)
		return
	}
	flushSharedSends(ctx, target, repoRoot)
	client, place := target.client, target.place()
	var list review.SharedList
	answer, err := client.ListReviewOverrides(ctx, target.repoURL)
	if err != nil {
		cache, found := review.LoadSharedCache(repoRoot, client.BaseURL, client.Workspace, target.repoURL)
		if !found {
			note("not read, and none were read before: %v", err)
			// What an earlier check synced from another repository or
			// workspace is not this one's, list or no list.
			if removed, err := review.DropSyncedElsewhere(repoRoot, place); err != nil {
				note("not merged: %v", err)
			} else if len(removed) > 0 {
				note("%d of another workspace or repository removed here", len(removed))
			}
			return
		}
		note("not read, so the list of %s stands: %v", cache.FetchedAt.UTC().Format("2006-01-02 15:04 UTC"), err)
		list = cache.List
	} else {
		list = sharedList(answer)
		if err := review.SaveSharedCache(repoRoot, review.SharedCache{
			Service: client.BaseURL, Workspace: client.Workspace, RepoURL: target.repoURL, FetchedAt: time.Now().UTC(), List: list,
		}); err != nil {
			note("the list could not be kept for a later check: %v", err)
		}
	}
	merge, err := review.MergeSharedOverrides(repoRoot, place, withoutQueuedUndos(repoRoot, place, list))
	if err != nil {
		note("not merged: %v", err)
		return
	}
	if len(merge.Undone) > 0 {
		// The user's own override, which still holds here: worth one line.
		fmt.Fprintf(errOut, "slopcop: a member undid %s of this clone for the workspace (%s); it still holds here. `slopcop override --list` says who, and `slopcop override --undo <id>` drops it here too.\n",
			countNoun(len(merge.Undone), "finding override"), strings.Join(merge.Undone, ", "))
	}
	if !list.Sharing {
		note("the workspace does not share them")
	}
	note("%d shared, %d new here, %d no longer shared and removed here", len(list.Overrides), len(merge.Added), len(merge.Removed))
}
