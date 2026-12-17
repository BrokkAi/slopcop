package report

import "github.com/BrokkAi/slopcop/internal/service"

// Health is the `health` block of a check's JSON report: set only when the
// repository's code health is in its watch or refactor band, or when the
// change edits one of its top refactor hotspots. It is a note for the agent
// to pass on, never part of the check's status or exit code.
type Health struct {
	// Repository is the repository's provider name, such as Acme/widgets.
	Repository string `json:"repository"`
	// State is the repository's code health state: watch, refactor, ok,
	// baseline, or another the service names.
	State string              `json:"state"`
	Bands service.HealthBands `json:"bands"`
	// StateBasis and Floor say what put the repository in its band, as
	// `slopcop health` reads them; absent from a service that does not
	// send them.
	StateBasis string               `json:"stateBasis,omitempty"`
	Floor      *service.HealthFloor `json:"floor,omitempty"`
	// Metrics are the metrics in the watch or refactor band, each against
	// the repository's baseline. `slopcop health` lists every metric.
	Metrics []service.HealthMetric `json:"metrics,omitempty"`
	// TouchedHotspots are the top refactor hotspots this change edits.
	TouchedHotspots []TouchedHotspot `json:"touchedHotspots,omitempty"`
	// Message is the sentence the CLI prints on stderr for the same note.
	Message string `json:"message"`
}

// TouchedHotspot is one of the repository's top refactor hotspots that the
// change edits. Rank is its place in the repository's list, from 1.
type TouchedHotspot struct {
	Rank int `json:"rank"`
	service.HealthHotspot
}
