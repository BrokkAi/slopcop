package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

const (
	// healthNoticeDisableEnv turns a check's code health note off, the JSON
	// block and the stderr line both, when set to any non-empty value.
	healthNoticeDisableEnv = "SLOPCOP_NO_HEALTH_NOTICE"
	// healthLookupTimeout bounds the code health lookup a check runs beside
	// its static half. A lookup still running then is dropped.
	healthLookupTimeout = 3 * time.Second
	// healthLookupGrace is the longest a check that has its result waits
	// for a lookup still running; one that answers later is dropped.
	healthLookupGrace = 500 * time.Millisecond
	// healthTopHotspots is how many of the repository's hotspots, highest
	// first, count as its top ones.
	healthTopHotspots = 10
	// healthNoticeInterval is how often a check prints one repository's
	// code health line on stderr at most.
	healthNoticeInterval = 24 * time.Hour
)

// fetchHealth reads a repository's code health; a test replaces it.
var fetchHealth = func(ctx context.Context, client *service.Client, repositoryID string) (service.Health, error) {
	return client.RepositoryHealth(ctx, repositoryID)
}

// healthLookup waits for a lookup startHealthLookup began, and returns its
// note, or nil when there is none to give.
type healthLookup func() *report.Health

func noHealth() *report.Health { return nil }

// startHealthLookup reads the code health of the repository with id
// repositoryID beside the check, and which of its top hotspots the change
// from base to tree edits. It never fails the check: a lookup that fails, or
// runs past healthLookupTimeout, gives no note.
func startHealthLookup(ctx context.Context, client *service.Client, repositoryID, root, base, tree string) healthLookup {
	if client == nil || repositoryID == "" || os.Getenv(healthNoticeDisableEnv) != "" {
		return noHealth
	}
	done := make(chan *report.Health, 1)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, healthLookupTimeout)
		defer cancel()
		health, err := fetchHealth(ctx, client.BestEffort(healthLookupTimeout), repositoryID)
		if err != nil {
			done <- nil
			return
		}
		changed, err := gitx.ChangedFiles(ctx, root, base, tree)
		if err != nil {
			changed = nil
		}
		done <- healthNote(health, changed)
	}()
	return func() *report.Health {
		grace := time.NewTimer(healthLookupGrace)
		defer grace.Stop()
		select {
		case note := <-done:
			return note
		case <-grace.C:
			return nil
		}
	}
}

// healthNote is the note a check gives about the repository's code health:
// nil unless the repository is in its watch or refactor band, or the change
// edits one of its top hotspots.
func healthNote(health service.Health, changed []string) *report.Health {
	touched := touchedHotspots(health.Hotspots, changed)
	banded := health.State == service.HealthWatch || health.State == service.HealthRefactor
	if !banded && len(touched) == 0 {
		return nil
	}
	note := &report.Health{
		Repository:      health.Repository.FullName,
		State:           health.State,
		Bands:           health.Bands,
		StateBasis:      health.StateBasis,
		Floor:           health.Floor,
		TouchedHotspots: touched,
	}
	for _, metric := range health.Metrics {
		if metric.Band != nil && (*metric.Band == service.HealthWatch || *metric.Band == service.HealthRefactor) {
			note.Metrics = append(note.Metrics, metric)
		}
	}
	note.Message = healthMessage(note)
	return note
}

// touchedHotspots are the repository's top hotspots among the changed
// paths. A hotspot with no complexity over the limit has nothing to
// simplify, so it does not count.
func touchedHotspots(hotspots []service.HealthHotspot, changed []string) []report.TouchedHotspot {
	edited := make(map[string]bool, len(changed))
	for _, path := range changed {
		edited[path] = true
	}
	var touched []report.TouchedHotspot
	for i, hotspot := range hotspots {
		if i == healthTopHotspots {
			break
		}
		if edited[hotspot.Path] && hotspot.ComplexityOverThreshold > 0 {
			touched = append(touched, report.TouchedHotspot{Rank: i + 1, HealthHotspot: hotspot})
		}
	}
	return touched
}

// healthMessage is the note in one line of sentences.
func healthMessage(note *report.Health) string {
	var sentences []string
	switch len(note.TouchedHotspots) {
	case 0:
	case 1:
		hotspot := note.TouchedHotspots[0]
		place := "top refactor hotspot"
		if hotspot.Rank > 1 {
			place = fmt.Sprintf("refactor hotspot #%d", hotspot.Rank)
		}
		sentences = append(sentences, fmt.Sprintf("You're editing %s, this repository's %s (%s over the limit).",
			report.Printable(hotspot.Path), place, functionCount(hotspot.FunctionsOverThreshold)))
	default:
		var named []string
		for i, hotspot := range note.TouchedHotspots {
			if i == 3 {
				named = append(named, fmt.Sprintf("and %d more", len(note.TouchedHotspots)-i))
				break
			}
			named = append(named, fmt.Sprintf("%s (#%d, %s over the limit)", report.Printable(hotspot.Path), hotspot.Rank, functionCount(hotspot.FunctionsOverThreshold)))
		}
		sentences = append(sentences, fmt.Sprintf("You're editing %d of this repository's top refactor hotspots: %s.",
			len(note.TouchedHotspots), strings.Join(named, ", ")))
	}
	if note.State == service.HealthWatch || note.State == service.HealthRefactor {
		band := fmt.Sprintf("This repository's code health is in its %s band", note.State)
		var metrics []string
		for _, metric := range note.Metrics {
			if metric.ChangePct != nil {
				metrics = append(metrics, fmt.Sprintf("%s %s", healthMetricName(metric.Key), signedPercent(*metric.ChangePct)))
			}
		}
		var reasons []string
		if len(metrics) > 0 {
			reasons = append(reasons, strings.Join(metrics, ", ")+" against its baseline")
		}
		if note.StateBasis == service.HealthBasisAbsolute || note.StateBasis == service.HealthBasisBoth {
			floorBand := note.State
			if note.Floor != nil && note.Floor.Band != "" {
				floorBand = note.Floor.Band
			}
			if floor := floorReason(note.Floor, floorBand); floor != "" {
				reasons = append(reasons, floor)
			}
		}
		if len(reasons) > 0 {
			band += " (" + strings.Join(reasons, "; ") + ")"
		}
		sentences = append(sentences, band+".")
	}
	switch {
	case len(note.TouchedHotspots) == 1:
		sentences = append(sentences, "Consider simplifying it, or propose a separate refactor.")
	case len(note.TouchedHotspots) > 1:
		sentences = append(sentences, "Consider simplifying them, or propose a separate refactor.")
	default:
		sentences = append(sentences, "Consider proposing a separate refactor: `slopcop health` lists the files to start with.")
	}
	return strings.Join(sentences, " ")
}

func functionCount(n int) string {
	if n == 1 {
		return "1 function"
	}
	return fmt.Sprintf("%d functions", n)
}

// printHealthNotice prints note on stderr, at most once a day for
// repoURL. Without a record of earlier notices it prints every time.
func printHealthNotice(w io.Writer, note *report.Health, repoURL string, now time.Time) {
	if note == nil {
		return
	}
	stamp, err := config.HealthNoticePath()
	if err == nil && !healthNoticeDue(stamp, repoURL, now) {
		return
	}
	if err == nil {
		recordHealthNotice(stamp, repoURL, now)
	}
	message := note.Message
	if message != "" {
		message = strings.ToLower(message[:1]) + message[1:]
	}
	fmt.Fprintln(w, "slopcop: "+message)
}

// healthNoticeDue says whether no code health line was printed for repoURL
// in the last healthNoticeInterval. A record that cannot be read says yes.
func healthNoticeDue(stamp, repoURL string, now time.Time) bool {
	last, ok := readHealthNotices(stamp)[repoURL]
	if !ok {
		return true
	}
	printed, err := time.Parse(time.RFC3339, last)
	if err != nil || printed.After(now) {
		return true
	}
	return now.Sub(printed) >= healthNoticeInterval
}

// recordHealthNotice notes that the line for repoURL was printed at now,
// and forgets the repositories whose last line no longer holds one back. A
// record that cannot be written never stops the check.
func recordHealthNotice(stamp, repoURL string, now time.Time) {
	notices := readHealthNotices(stamp)
	for repository, last := range notices {
		printed, err := time.Parse(time.RFC3339, last)
		if err != nil || now.Sub(printed) >= healthNoticeInterval {
			delete(notices, repository)
		}
	}
	notices[repoURL] = now.UTC().Format(time.RFC3339)
	data, err := json.Marshal(notices)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(stamp), 0o700); err != nil {
		return
	}
	// Written whole and renamed into place, so a check running beside this
	// one reads the old record or the new one, never a torn one. Two checks
	// that start together may each print the line once.
	temp, err := os.CreateTemp(filepath.Dir(stamp), ".health-notice-*")
	if err != nil {
		return
	}
	_, writeErr := temp.Write(append(data, '\n'))
	if closeErr := temp.Close(); writeErr != nil || closeErr != nil || os.Rename(temp.Name(), stamp) != nil {
		_ = os.Remove(temp.Name())
	}
}

func readHealthNotices(stamp string) map[string]string {
	return readJSONMap[string](stamp)
}

// readJSONMap reads a JSON object of notice records from path; a file that
// is missing or unreadable reads as empty.
func readJSONMap[V any](path string) map[string]V {
	notices := map[string]V{}
	data, err := os.ReadFile(path)
	if err != nil {
		return notices
	}
	if json.Unmarshal(data, &notices) != nil || notices == nil {
		return map[string]V{}
	}
	return notices
}
