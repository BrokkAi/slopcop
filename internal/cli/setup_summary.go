package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/review"
	"github.com/BrokkAi/slopcop/internal/service"
)

// maxSummaryReviewers is the most reviewers the service accepts in a local
// review summary.
const maxSummaryReviewers = 8

// localReviewPlan is what a check says about its local review before it
// runs: both halves, or the rules alone and why. Nil in ai mode, which sends
// no request. See service.LocalReview for what it never holds.
func localReviewPlan(mode, fallback string, reviewers int, version string) *service.LocalReview {
	plan := service.LocalReview{Reviewers: min(max(reviewers, 0), maxSummaryReviewers), CLIVersion: summaryVersion(version)}
	switch {
	case mode == modeBoth:
		plan.Mode = service.LocalReviewBoth
	case mode != modeStatic:
		return nil
	case fallback == staticForCI:
		plan.Mode, plan.Skipped = service.LocalReviewStatic, service.SkippedCI
	case fallback == staticForNoReviewers:
		plan.Mode, plan.Skipped = service.LocalReviewStatic, service.SkippedNoReviewers
	default:
		plan.Mode, plan.Skipped = service.LocalReviewStatic, service.SkippedChosen
	}
	return &plan
}

// configuredReviewers is how many reviewers the user config names.
func configuredReviewers(cfg config.Config) int {
	if cfg.Review == nil {
		return 0
	}
	return len(cfg.Review.Reviewers)
}

// hookReviewPlan is the plan of a Stop hook's check, which only ever runs
// the rules and so says nothing about the reviewers on this machine.
func hookReviewPlan(reviewers int, version string) *service.LocalReview {
	return &service.LocalReview{
		Mode: service.LocalReviewStatic, Skipped: service.SkippedHook,
		Reviewers: min(max(reviewers, 0), maxSummaryReviewers), CLIVersion: summaryVersion(version),
	}
}

// summaryVersion is version when the service would keep it: a plain token of
// at most 64 bytes. A development build's version may be anything.
func summaryVersion(version string) string {
	if version == "" || len(version) > 64 {
		return ""
	}
	for _, r := range version {
		plain := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' || r == '+'
		if !plain {
			return ""
		}
	}
	return version
}

// summarize counts how the reviewers of verdict ended: a reviewer whose
// status is not failed finished. A stand-in counts as a reviewer of its own.
func summarize(plan service.LocalReview, verdict review.Verdict) service.LocalReviewSummary {
	summary := service.LocalReviewSummary{LocalReview: plan, Reused: verdict.Reused}
	for _, reviewer := range verdict.Reviewers {
		if reviewer.Status == review.StatusFailed {
			summary.Failed++
		} else {
			summary.Finished++
		}
	}
	summary.Finished = min(summary.Finished, maxSummaryReviewers)
	summary.Failed = min(summary.Failed, maxSummaryReviewers)
	return summary
}

// reportReviewSummary tells the service, after a check that ran both halves,
// how many reviewers finished and failed. It is all the service learns of
// the review unless the workspace tracks reviews, and it is best-effort: the
// check's output and exit code are the same whether or not it lands.
func reportReviewSummary(cmd *cobra.Command, plan *service.LocalReview, static staticOutcome, client *service.Client, verdict review.Verdict, verbose bool) {
	response := static.response
	if plan == nil || plan.Mode != service.LocalReviewBoth || response == nil || client == nil || response.CheckID == "" || !response.KnownStatus() {
		return
	}
	// A review of an empty change ran no reviewer and says nothing.
	if verdict.Status == review.StatusEmpty {
		return
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), reviewReportTimeout)
	defer cancel()
	limited := client.BestEffort(reviewReportTimeout)
	if workspace := firstWorkspaceID(response.WorkspaceID, client.Workspace); workspace != "" {
		limited.Workspace = workspace
	}
	if _, err := limited.ReportReviewSummary(ctx, response.CheckID, summarize(*plan, verdict)); err != nil && verbose {
		fmt.Fprintf(cmd.ErrOrStderr(), "slopcop: review summary not reported: %v\n", err)
	}
}

// printSetupNotes prints what the service says the caller's setup is
// missing, one line each. The wording is the service's.
func printSetupNotes(w io.Writer, response *service.Response) {
	if response == nil {
		return
	}
	for _, note := range response.Setup {
		if note.Message != "" {
			fmt.Fprintf(w, "Setup: %s\n", note.Message)
		}
	}
}
