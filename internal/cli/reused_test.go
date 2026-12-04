package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
)

func TestReusedLineNamesTheTeammateAndSaysNoCharge(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		started time.Time
		want    string
	}{
		{now.Add(-20 * time.Second), "Sam started just now"},
		{now.Add(-70 * time.Second), "Sam started a minute ago"},
		{now.Add(-3 * time.Minute), "Sam started 3 minutes ago"},
	} {
		line := reusedLine(service.ReusedFrom{Name: "Sam", StartedAt: tc.started}, now)
		if !strings.Contains(line, tc.want) || !strings.Contains(line, "not charged") {
			t.Errorf("reusedLine = %q, want it to contain %q and say it was not charged", line, tc.want)
		}
	}
	// A display name is the service's text: no escape reaches the terminal.
	line := reusedLine(service.ReusedFrom{Name: "Sam\x1b[2J", StartedAt: now}, now)
	if strings.ContainsRune(line, '\x1b') {
		t.Errorf("reusedLine kept a control character: %q", line)
	}
}

func TestResponseReadsReusedFrom(t *testing.T) {
	var response service.Response
	body := `{"status":"clean","baseCommit":"x","findings":[],"incomplete":[],"checks":[],
		"reusedFrom":{"name":"Sam","startedAt":"2026-12-04T11:57:00Z"}}`
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatal(err)
	}
	if response.ReusedFrom == nil || response.ReusedFrom.Name != "Sam" ||
		!response.ReusedFrom.StartedAt.Equal(time.Date(2026, 12, 4, 11, 57, 0, 0, time.UTC)) {
		t.Fatalf("ReusedFrom = %+v", response.ReusedFrom)
	}
}
