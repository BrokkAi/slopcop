package prcomment

import (
	"testing"

	"github.com/BrokkAi/slopcop/internal/service"
)

func TestOverlapLinksOnlyAnHTTPSPage(t *testing.T) {
	for raw, want := range map[string]string{
		"https://slopcop.example/app/checks/a(1)": "> [!NOTE]\n> Both. [View the App's check](https://slopcop.example/app/checks/a%281%29).\n",
		"http://slopcop.example/app/checks/a1":    "> [!NOTE]\n> Both.\n",
		"javascript:alert(1)":                     "> [!NOTE]\n> Both.\n",
		"":                                        "> [!NOTE]\n> Both.\n",
	} {
		r := Report{PullRequestOverlap: &service.PullRequestOverlap{Message: "Both.", AppCheckURL: raw}}
		if got := Overlap(r); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
	if got := Overlap(Report{PullRequestOverlap: &service.PullRequestOverlap{Message: " \n"}}); got != "" {
		t.Errorf("an empty message: %q", got)
	}
	if got := OverlapLine(Report{PullRequestOverlap: &service.PullRequestOverlap{Message: "One\nline.\x1b[2J"}}); got != "One line.�[2J" {
		t.Errorf("line = %q", got)
	}
}
