package service

import (
	"context"
	"encoding/json"
	"net/url"
)

// The code health states a repository can be in.
const (
	// HealthNotMeasured: the default branch has no measurement yet.
	HealthNotMeasured = "not_measured"
	// HealthNotSupported: the newest measurement found too little
	// production code to describe.
	HealthNotSupported = "not_supported"
	// HealthBaseline: measured, but the baseline is not complete yet, so no
	// metric has a band.
	HealthBaseline = "baseline"
	HealthOK       = "ok"
	// HealthWatch: a metric is past the watch band above its baseline.
	HealthWatch = "watch"
	// HealthRefactor: a metric is past the refactor band above its baseline.
	HealthRefactor = "refactor"
)

// What put a repository in its band, as Health.StateBasis names it.
const (
	// HealthBasisRelative: a metric is past a band above its baseline.
	HealthBasisRelative = "relative"
	// HealthBasisAbsolute: the complexity over the limit per measured file
	// is past a fixed floor, whatever the baseline says.
	HealthBasisAbsolute = "absolute"
	// HealthBasisBoth: both of the above.
	HealthBasisBoth = "both"
)

// Health is the GET /v1/repositories/{id}/health body: a repository's code
// health, measured on its default branch once a day, each metric against
// the repository's own baseline. Fields this version does not know are kept
// in Raw only.
type Health struct {
	Repository HealthRepository `json:"repository"`
	State      string           `json:"state"`
	Bands      HealthBands      `json:"bands"`
	// BaselineSnapshots counts the measurements the baseline has so far,
	// at most BaselineSnapshotsNeeded.
	BaselineSnapshots       int  `json:"baselineSnapshots"`
	BaselineSnapshotsNeeded int  `json:"baselineSnapshotsNeeded"`
	GatheringHistory        bool `json:"gatheringHistory"`
	// StateBasis says what put the repository in its watch or refactor
	// band: relative, absolute or both. Empty from a service that does not
	// send it, which judged by the baseline alone.
	StateBasis string `json:"stateBasis,omitempty"`
	// Floor is the fixed threshold that applies whatever the baseline
	// says, absent from a service that does not send it.
	Floor *HealthFloor `json:"floor,omitempty"`
	// Latest is the newest measurement, absent before the first.
	Latest   *HealthLatest   `json:"latest,omitempty"`
	Metrics  []HealthMetric  `json:"metrics"`
	Hotspots []HealthHotspot `json:"hotspots"`
	// Raw is the body as the service sent it.
	Raw json.RawMessage `json:"-"`
}

// HealthRepository names the repository the answer is about.
type HealthRepository struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	FullName string `json:"fullName"`
}

// HealthBands are how far above its baseline, in percent, a metric is in
// the watch band and in the refactor band.
type HealthBands struct {
	WatchPct    float64 `json:"watchPct"`
	RefactorPct float64 `json:"refactorPct"`
}

// HealthFloor is the fixed threshold under the baseline-relative bands: a
// repository with ComplexityPerFile points of complexity over the limit per
// measured file at or above WatchAt is in its watch band, and at or above
// RefactorAt in its refactor band. Band is the band the floor alone gives.
type HealthFloor struct {
	Band              string  `json:"band,omitempty"`
	ComplexityPerFile float64 `json:"complexityPerFile"`
	WatchAt           float64 `json:"watchAt"`
	RefactorAt        float64 `json:"refactorAt"`
}

// HealthLatest is the newest measurement.
type HealthLatest struct {
	Day       string         `json:"day"`
	CommitSHA string         `json:"commitSha"`
	Coverage  HealthCoverage `json:"coverage"`
}

// HealthCoverage is what a measurement read.
type HealthCoverage struct {
	MeasuredFiles int `json:"measuredFiles"`
}

// HealthMetric is one metric of the newest measurement against the
// baseline. Baseline, ChangePct and Band are nil until the baseline is
// complete; Band is "ok", "watch" or "refactor".
type HealthMetric struct {
	Key       string   `json:"key"`
	Latest    *float64 `json:"latest"`
	Baseline  *float64 `json:"baseline"`
	ChangePct *float64 `json:"changePct"`
	Band      *string  `json:"band"`
}

// HealthHotspot is a file to start a refactor with: changed often, depended
// on by many files, and complex. The service lists them highest score first.
type HealthHotspot struct {
	Path string `json:"path"`
	// Churn counts the commits in the last 90 days that touched the file.
	Churn int `json:"churn"`
	// Dependents counts the measured files that depend on it.
	Dependents              int     `json:"dependents"`
	FunctionsOverThreshold  int     `json:"functionsOverThreshold"`
	ComplexityOverThreshold int     `json:"complexityOverThreshold"`
	Score                   float64 `json:"score"`
}

// RepositoryHealth reads the code health of one repository of the login's
// workspace, by its id in the repository listing.
func (c *Client) RepositoryHealth(ctx context.Context, repositoryID string) (Health, error) {
	path := repositoriesPath + "/" + url.PathEscape(repositoryID) + "/health"
	var raw json.RawMessage
	if err := c.read(ctx, path, &raw); err != nil {
		return Health{}, err
	}
	var decoded Health
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return Health{}, err
	}
	decoded.Raw = raw
	return decoded, nil
}
