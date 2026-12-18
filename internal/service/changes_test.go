package service

import "testing"

func TestChangesPlanTextAndStanding(t *testing.T) {
	left, included := 37.5, 150.0
	active := Changes{Plan: "team", Status: ChangesActive, PeriodEndsAt: "2027-01-01T00:00:00Z", ChangesIncluded: &included, ChangesLeft: &left, ChangesUsed: 112.5}
	cases := []struct {
		name           string
		edit           func(c *Changes)
		plan, standing string
	}{
		{"active", func(*Changes) {}, "Team", "37.5 of 150 changes left this period, until 2027-01-01"},
		{"credits", func(c *Changes) { c.Credits, c.CreditsSpendable = 1, 1 }, "Team", "37.5 of 150 changes left this period, until 2027-01-01; 1 change credit"},
		{"trial", func(c *Changes) { c.Status = ChangesTrialing }, "Team (trial, until 2027-01-01)", "37.5 of 150 changes left this period, until 2027-01-01"},
		{"free month", func(c *Changes) { c.Plan, c.Status = "solo", ChangesFreeMonth }, "Solo (free month, until 2027-01-01)", "37.5 of 150 changes left this period, until 2027-01-01"},
		{"ends", func(c *Changes) { c.EndsAtPeriodEnd = true }, "Team (ends 2027-01-01)", "37.5 of 150 changes left this period, until 2027-01-01"},
		{"downgrade", func(c *Changes) { c.NextPlan, c.NextPlanFrom = "solo", "2027-01-01T00:00:00Z" }, "Team (Solo from 2027-01-01)", "37.5 of 150 changes left this period, until 2027-01-01"},
		{"paused", func(c *Changes) { c.Status = ChangesPaused }, "Team (paused)", "paused: static checks are skipped until a workspace owner picks a plan"},
		{"unlimited", func(c *Changes) { c.Plan, c.ChangesIncluded, c.ChangesLeft = "enterprise", nil, nil }, "Enterprise", "112.5 changes used this period, no fixed allowance, until 2027-01-01"},
	}
	for _, tc := range cases {
		changes := active
		tc.edit(&changes)
		if got := changes.PlanText(); got != tc.plan {
			t.Errorf("%s: PlanText = %q, want %q", tc.name, got, tc.plan)
		}
		if got := changes.Standing(); got != tc.standing {
			t.Errorf("%s: Standing = %q, want %q", tc.name, got, tc.standing)
		}
	}
	var none *Changes
	if none.PlanText() != "" || none.Standing() != "" || none.Paused() || none.Unlimited() {
		t.Error("a nil Changes says something")
	}
}
