package service

import (
	"fmt"
	"strconv"
	"strings"
)

// The Changes.Status values.
const (
	ChangesActive    = "active"
	ChangesTrialing  = "trialing"
	ChangesFreeMonth = "free_month"
	ChangesPaused    = "paused"
)

// Changes mirrors the service's ChangeUsage: the workspace's plan when it is
// priced by reviewed change, in place of Credits. A service that prices by
// check, or one from before plans, leaves it out, and the CLI then says what
// it said before.
type Changes struct {
	// Plan is the plan's key: free, solo, team, scale, business or
	// enterprise.
	Plan string `json:"plan"`
	// Status is active, trialing, free_month or paused.
	Status string `json:"status"`
	// PeriodStartedAt and PeriodEndsAt bound the allowance period; the next
	// allowance starts at PeriodEndsAt.
	PeriodStartedAt string `json:"periodStartedAt"`
	PeriodEndsAt    string `json:"periodEndsAt"`
	// ChangesIncluded and ChangesLeft are the period's allowance and what is
	// left of it, in changes (a small change counts half). Both are nil for
	// a plan with no fixed number.
	ChangesIncluded *float64 `json:"changesIncluded,omitempty"`
	ChangesUsed     float64  `json:"changesUsed"`
	ChangesLeft     *float64 `json:"changesLeft,omitempty"`
	// Credits are the change credits held, and CreditsSpendable those the
	// workspace may spend now, within its plan and spend cap.
	Credits          float64 `json:"credits"`
	CreditsSpendable float64 `json:"creditsSpendable"`
	// Low says less than a fifth of the period's changes is left, credits
	// included. RunOut says nothing is left to fund a new change: its static
	// check is skipped until the next period, more credits or another plan.
	Low    bool `json:"low"`
	RunOut bool `json:"runOut"`
	// PlanURL is where an owner manages the plan.
	PlanURL string `json:"planUrl,omitempty"`
	// NextPlan and NextPlanFrom name a downgrade waiting for the paid
	// period to end.
	NextPlan     string `json:"nextPlan,omitempty"`
	NextPlanFrom string `json:"nextPlanFrom,omitempty"`
	// EndsAtPeriodEnd says the plan is set to end at PeriodEndsAt and not
	// renew.
	EndsAtPeriodEnd bool `json:"endsAtPeriodEnd,omitempty"`
}

// PlanTitle is a plan key as the product names it.
func PlanTitle(plan string) string {
	switch plan {
	case "":
		return ""
	}
	return strings.ToUpper(plan[:1]) + plan[1:]
}

// Paused says the workspace's plan is paused: a trial or free month ended
// without a plan, so no static check runs.
func (c *Changes) Paused() bool { return c != nil && c.Status == ChangesPaused }

// Unlimited says the plan has no fixed allowance.
func (c *Changes) Unlimited() bool { return c != nil && c.ChangesIncluded == nil }

// PeriodEnd is the day the next allowance starts, as YYYY-MM-DD, or "" when
// the service did not say.
func (c *Changes) PeriodEnd() string { return day(c.PeriodEndsAt) }

// Count is a number of changes as a person reads it: whole, or with the half
// a small change counts.
func Count(changes float64) string {
	return strconv.FormatFloat(changes, 'f', -1, 64)
}

// CountNoun is Count with change or changes after it.
func CountNoun(changes float64, noun string) string {
	if changes == 1 {
		return "1 " + noun
	}
	return Count(changes) + " " + noun + "s"
}

// Standing is one line on the plan's allowance: what is left this period and
// the change credits, without the plan's name.
func (c *Changes) Standing() string {
	if c == nil {
		return ""
	}
	var text string
	switch {
	case c.Paused():
		text = "paused: static checks are skipped until a workspace owner picks a plan"
	case c.Unlimited():
		text = fmt.Sprintf("%s used this period, no fixed allowance", CountNoun(c.ChangesUsed, "change"))
	default:
		text = fmt.Sprintf("%s of %s left this period", Count(*c.ChangesLeft), CountNoun(*c.ChangesIncluded, "change"))
	}
	if end := c.PeriodEnd(); end != "" && !c.Paused() {
		text += ", until " + end
	}
	if c.Credits > 0 || c.CreditsSpendable > 0 {
		text += fmt.Sprintf("; %s", CountNoun(c.Credits, "change credit"))
		if c.CreditsSpendable != c.Credits {
			text += fmt.Sprintf(" (%s spendable within the spend cap)", Count(c.CreditsSpendable))
		}
	}
	return text
}

// PlanText names the plan with its state: a trial, a free month, a plan set
// to end, or a downgrade waiting.
func (c *Changes) PlanText() string {
	if c == nil {
		return ""
	}
	text := PlanTitle(c.Plan)
	end := c.PeriodEnd()
	switch c.Status {
	case ChangesTrialing:
		text += " (trial"
	case ChangesFreeMonth:
		text += " (free month"
	case ChangesPaused:
		return text + " (paused)"
	default:
		text += " ("
	}
	switch {
	case c.EndsAtPeriodEnd && end != "":
		text += sep(text) + "ends " + end
	case c.NextPlan != "" && day(c.NextPlanFrom) != "":
		text += sep(text) + PlanTitle(c.NextPlan) + " from " + day(c.NextPlanFrom)
	case c.Status != ChangesActive && end != "":
		text += sep(text) + "until " + end
	}
	if strings.HasSuffix(text, " (") {
		return strings.TrimSuffix(text, " (")
	}
	return text + ")"
}

// sep is what goes between the parts PlanText puts in its parentheses.
func sep(text string) string {
	if strings.HasSuffix(text, "(") {
		return ""
	}
	return ", "
}

// day is the date part of an RFC 3339 time, or "" when it has none.
func day(value string) string {
	if len(value) < 10 {
		return ""
	}
	return value[:10]
}
