package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Run performs or reuses a review; setup failures become a failed Verdict.
func Run(ctx context.Context, store *Store, capture Capture, opts Options) Verdict {
	v := Verdict{Status: StatusFailed, Capture: capture, Time: time.Now().UTC()}
	key, contentKey, configKey := "", "", ""
	// The reviewers can run for minutes and the checkout may switch branches
	// meanwhile, so every read and write of the round ledger below names the
	// branch the snapshot was taken on, not the one checked out by then.
	branch := capture.Branch
	save := func() {
		if err := store.saveOn(branch, Record{Mode: opts.Mode, Verdict: v, ReuseKey: key, ContentKey: contentKey, ConfigKey: configKey}); err != nil {
			v.Status = StatusFailed
			v.Error = "save state: " + err.Error()
		}
	}
	if len(opts.Settings.Reviewers) == 0 {
		v.Error = "no reviewers are configured: run `slopcop init` to pick them from what is available, or set review.reviewers in the user config"
		save()
		return v
	}
	if capture.Empty() {
		v.Status = StatusEmpty
		save()
		return v
	}
	timeout := opts.Settings.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	order := opts.Settings.Reviewers
	minCompleted := opts.Settings.minCompleted()
	in := discoverIntent(opts.Intent)
	v.IntentSource = in.Source
	commands := map[Family][]string{}
	adapters := map[Family]string{}
	var copilot *copilotCatalog
	for _, f := range slices.Concat(order, opts.Settings.Fallbacks) {
		commands[f] = CommandFor(f, opts.Settings)
		adapters[f] = AdapterFor(f, opts.Settings)
		if adapters[f] == copilotAdapter && copilot == nil {
			copilot = newCopilotCatalog(commands[f])
		}
	}
	keyParts := []any{capture.MergedIn, capture.Unattributed, capture.BaseTree, capture.Tree, capture.CheckedTree(), in.Text, reviewRevision, order, opts.Settings.Fallbacks, effortKeys(order, opts.Settings.ReviewerEfforts, opts.Settings), effortKeys(opts.Settings.Fallbacks, opts.Settings.FallbackEfforts, opts.Settings), minCompleted, commands, ollamaIdentity(opts.Settings)}
	contentParts := []any{capture.MergedIn, capture.Unattributed, capture.BaseTree, capture.Tree, capture.CheckedTree(), reviewRevision, order, opts.Settings.Fallbacks, effortKeys(order, opts.Settings.ReviewerEfforts, opts.Settings), effortKeys(opts.Settings.Fallbacks, opts.Settings.FallbackEfforts, opts.Settings), minCompleted, commands, ollamaIdentity(opts.Settings)}
	// The non-code files change the prompt, so they are part of both keys.
	// They are left out when there are none, so that a review saved before
	// the non-code scope existed, whose prompt is unchanged, is still reused.
	if len(capture.NonCode) > 0 {
		keyParts = append(keyParts, capture.NonCode)
		contentParts = append(contentParts, capture.NonCode)
	}
	// So do the files left out of the reviewed tree, and, as the non-code
	// files are, they are left out when there are none.
	if len(capture.LeftOut) > 0 {
		keyParts = append(keyParts, capture.LeftOut)
		contentParts = append(contentParts, capture.LeftOut)
	}
	configParts := []any{"patchReuse", reviewRevision, order, opts.Settings.Fallbacks, effortKeys(order, opts.Settings.ReviewerEfforts, opts.Settings), effortKeys(opts.Settings.Fallbacks, opts.Settings.FallbackEfforts, opts.Settings), minCompleted, commands, ollamaIdentity(opts.Settings)}
	// A pinned model changes who reads the change. Pins are left out when
	// there are none, so a review saved before pins existed is still reused.
	if pins := pinnedModels(opts.Settings, slices.Concat(order, opts.Settings.Fallbacks)); len(pins) > 0 {
		mark := map[string]map[Family]string{"pinnedModels": pins}
		keyParts = append(keyParts, mark)
		contentParts = append(contentParts, mark)
		configParts = append(configParts, mark)
	}
	// A second pass changes what the reviewers are asked. Its mark is left
	// out when the setting is off, so turning it on or off runs the review
	// again and a review without it keeps the key it always had.
	if opts.Settings.SecondPass {
		mark := map[string]int{"secondPass": secondPassRevision}
		keyParts = append(keyParts, mark)
		contentParts = append(contentParts, mark)
		configParts = append(configParts, mark)
	}
	configData, _ := json.Marshal(configParts)
	configHash := sha256.Sum256(configData)
	configKey = hex.EncodeToString(configHash[:])
	keyData, _ := json.Marshal(keyParts)
	hash := sha256.Sum256(keyData)
	key = hex.EncodeToString(hash[:])
	contentData, _ := json.Marshal(contentParts)
	contentHash := sha256.Sum256(contentData)
	contentKey = hex.EncodeToString(contentHash[:])
	previous, err := store.Last()
	if err != nil {
		v.Error = "read last review: " + err.Error()
		return v
	}
	// The finding overrides are not part of the reuse key: overriding a
	// finding of the last review takes effect on that review, without running
	// it again.
	overrides, err := LoadFindingOverrides(opts.Root)
	if err != nil {
		v.Error = "read review finding overrides: " + err.Error()
		save()
		return v
	}
	rounds, err := store.roundsOn(branch)
	if err != nil {
		v.Error = "read earlier review rounds: " + err.Error()
		return v
	}
	// Like the finding overrides, the earlier rounds' overrides are not part
	// of the reuse key.
	accepted := acceptedFindings(opts.Root, rounds, capture)
	// An override follows its lines to where they are in the reviewed tree.
	// Only the ranges used here move; the stored overrides are not rewritten.
	if previous != nil {
		reviewed := previous.Verdict
		reviewed.Capture = capture
		overrides = reviewed.located(opts.Root, overrides)
	} else {
		overrides = locateOverrides(opts.Root, capture.CheckedTree(), overrides, ChangedPaths(capture.Numstat))
	}
	// Only a review every reviewer finished is reused; a reviewer that
	// failed gets another chance on the next check. Its status is worked out
	// again from the replies, since the finding overrides may have changed
	// since. A review whose reviewers were told to leave out a finding whose
	// override was since undone runs again, so they can report it.
	//
	// A review with a new finding override is reused under a new intent too:
	// the override promises that the next check of the same content leaves the
	// finding out of that review, and a message such as "defer that one"
	// changes only the intent.
	if previous != nil && (previous.Status == StatusClean || previous.Status == StatusFindings) && groupVerdict(previous.Reviewers) != StatusFailed &&
		(previous.ReuseKey == key || previous.ContentKey == contentKey && newlyOverridden(previous.Verdict, overrides)) &&
		stillOverridden(previous.PromptOverrides, overrides) {
		v = previous.Verdict
		v.Reused = true
		v.Reviewers = withoutUsage(v.Reviewers)
		v.Status, v.Incomplete = reviewStatus(v.Reviewers, minCompleted)
		v.applyOverrides(overrides, accepted)
		// Its round is of the branch it ran on; reused on another branch,
		// it keeps what each finding repeated there.
		if previous.Capture.Branch == branch {
			v.converge(opts.Root, rounds)
		} else {
			v.recount()
		}
		v.settleOverrides(opts.Root)
		save()
		return v
	}
	// Asking the agent to amend a commit message or squash commits adds a
	// user message, which changes the intent but not the code. A tree this
	// review already passed and that is still approved for push is not
	// reviewed again only for that: the gate would let it through anyway,
	// and a second run could only withdraw an approval the code still has.
	if previous != nil && previous.Status == StatusClean && groupVerdict(previous.Reviewers) == StatusClean &&
		previous.ContentKey != "" && previous.ContentKey == contentKey && approvedTree(opts.Root, capture.Tree) &&
		stillOverridden(previous.PromptOverrides, overrides) {
		v = previous.Verdict
		v.Reused = true
		v.Reviewers = withoutUsage(v.Reviewers)
		v.settleOverrides(opts.Root)
		save()
		return v
	}
	// After the base moves under a branch whose last review was clean, the
	// reviewers read only what changed since that review's snapshot: what the
	// new base brought in, merge resolutions and any edit since. They are
	// asked how it and the change bear on each other, so a merge of a busy
	// base does not review the whole change again, while a base change that
	// breaks it is still read. A delta as large as the change is reviewed as
	// a whole change. The approval is still of this snapshot's tree, once this
	// check passes.
	promptCapture := capture
	if from := sinceCleanFrom(previous, capture, configKey, overrides); from != nil {
		if since, reuse, err := sinceClean(opts.Root, capture, from.Capture, opts.Scope); err == nil && reuse != nil {
			promptCapture = since
			v.PatchReuse = reuse
		}
	}
	// A failed record invalidates override eligibility before any adapter starts.
	if err = store.saveOn(branch, Record{Mode: opts.Mode, Verdict: v}); err != nil {
		v.Error = "invalidate last review: " + err.Error()
		return v
	}
	dir, err := os.MkdirTemp(store.dir, "review-"+time.Now().UTC().Format("20060102T150405")+"-")
	if err != nil {
		v.Error = "create review log directory: " + err.Error()
		save()
		return v
	}
	v.LogDir = dir
	TrimLogs(store.dir)
	overriddenText, shown := overriddenSection(overrides, capture)
	v.PromptOverrides = shown
	history := earlierRounds(opts.Root, rounds, capture) + overriddenText
	if v.PatchReuse != nil {
		history = sinceCleanBrief(v.PatchReuse.From, capture) + history
	}
	p := &panel{ctx: ctx, root: opts.Root, trees: reviewTrees{base: promptCapture.BaseTree, checked: capture.CheckedTree()}, dir: dir, timeout: timeout, commands: commands, adapters: adapters, copilot: copilot, models: opts.Settings.Models, min: minCompleted, fallbacks: slices.Clone(opts.Settings.Fallbacks), reviewerEfforts: opts.Settings.ReviewerEfforts, fallbackEfforts: slices.Clone(opts.Settings.FallbackEfforts)}
	p.prompt = func(f Family) string {
		return reviewPrompt(promptCapture, in, history, adapters[f])
	}
	round := nextRound(rounds)
	p.second = func(f Family) string { return secondPass(opts.Settings.SecondPass, round, promptCapture, adapters[f]) }
	prompt := reviewPrompt(promptCapture, in, history, adapters[order[0]])
	if err = os.WriteFile(filepath.Join(dir, "prompt.txt"), []byte(prompt), 0600); err != nil {
		v.Error = "write review prompt: " + err.Error()
		save()
		return v
	}
	// Nothing above starts a reviewer, so whoever must be told that the
	// reviewers run, and what they can read, hears it before the first does.
	if opts.Starting != nil {
		opts.Starting()
	}
	v.Reviewers = p.run(order)
	settle(v.Reviewers, opts.Settings)
	v.DurationsMs = p.durations
	v.DurationMs = time.Since(v.Time).Milliseconds()
	v.Status, v.Incomplete = reviewStatus(v.Reviewers, minCompleted)
	// Again, now that the findings name the files they cite.
	v.applyOverrides(v.located(opts.Root, overrides), accepted)
	v.Convergence = &Convergence{Round: round}
	v.converge(opts.Root, rounds)
	v.settleOverrides(opts.Root)
	if err = store.saveOn(branch, Record{Mode: opts.Mode, Verdict: v, ReuseKey: key, ContentKey: contentKey, ConfigKey: configKey}); err != nil {
		v.Status = StatusFailed
		v.Error = "save review: " + err.Error()
	}
	return v
}

// approvedTree says whether tree is approved for push. A tree whose approval
// cannot be read is treated as not approved, so it is reviewed again.
func approvedTree(root, tree string) bool {
	approved, err := Reviewed(root, tree)
	return err == nil && approved
}

// TrimLogs keeps the newest twenty review and the newest twenty probe log
// directories in a state directory, by timestamped name.
func TrimLogs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, prefix := range []string{"review-", "probe-"} {
		var names []string
		for _, v := range entries {
			if v.IsDir() && strings.HasPrefix(v.Name(), prefix) {
				names = append(names, v.Name())
			}
		}
		sort.Strings(names)
		for len(names) > 20 {
			_ = os.RemoveAll(filepath.Join(dir, names[0]))
			names = names[1:]
		}
	}
}

func effortKeys(families []Family, efforts []string, settings Settings) []string {
	out := make([]string, len(families))
	for i, f := range families {
		e := slotEffort(efforts, i)
		if a := AdapterFor(f, settings); !IsChatAdapter(a) && a != ollamaAdapter && a != copilotAdapter {
			e = effectiveEffort(e)
		}
		out[i] = e
	}
	return out
}
