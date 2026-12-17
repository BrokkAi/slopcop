package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/gitx"
	"github.com/BrokkAi/slopcop/internal/report"
	"github.com/BrokkAi/slopcop/internal/service"
)

// listedHotspots is how many hotspots the human format of `slopcop health`
// lists; --format json keeps them all.
const listedHotspots = 10

type healthOptions struct {
	root      string
	format    string
	workspace string
}

func newHealthCommand(serviceURL *string, version string) *cobra.Command {
	opts := &healthOptions{}
	command := &cobra.Command{
		Use:   "health",
		Short: "Show this checkout's repository's code health trend and refactor hotspots",
		Long: `Show the code health of the repository the origin remote names, as the
workspace measures it on the default branch once a day.

Each metric is compared with the repository's own baseline, the median of its
first measurements. A metric 15% or more above its baseline is in the watch
band, and 30% or more in the refactor band. A fixed floor applies as well,
whatever the baseline says: enough complexity over the limit per measured
file puts the repository in its watch or refactor band on its own. The state
is the highest band either gives, and the State line says which put it
there. Until the baseline is complete only the floor can give a band.

Hotspots are the files to start a refactor with: changed often, depended on by
many files, and complex. They are listed highest first. The human format lists
the first ` + strconv.Itoa(listedHotspots) + `; --format json prints the whole answer.

A check says when the repository is in its watch or refactor band, or when the
change edits one of its top hotspots: see 'slopcop check'.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHealth(cmd, opts, *serviceURL, version)
		},
	}
	command.Flags().StringVar(&opts.root, "root", ".", "repository path")
	addFormatFlag(command, &opts.format)
	addWorkspaceFlag(command, false, &opts.workspace)
	return command
}

func runHealth(cmd *cobra.Command, opts *healthOptions, serviceFlag, version string) error {
	if err := checkFormat(opts.format); err != nil {
		return err
	}
	repoRoot, err := gitx.Toplevel(opts.root)
	if err != nil {
		return err
	}
	origin, err := gitx.OriginURL(repoRoot)
	if err != nil {
		return err
	}
	repoURL, err := gitx.CanonicalRepoURL(origin)
	if err != nil {
		return err
	}
	client, err := accountClient(cmd, serviceFlag, version)
	if err != nil {
		return err
	}
	cfg, _ := config.Load()
	if err := useWorkspace(cmd.Context(), client, chooseWorkspace(opts.workspace, cfg, client.BaseURL, repoURL)); err != nil {
		return serviceFailure(cmd, err)
	}
	repository, err := repositoryStatus(cmd.Context(), client, repoURL)
	if err != nil {
		return serviceFailure(cmd, err)
	}
	switch {
	case repository.State == statusUnsupported:
		return fmt.Errorf("%s is not on github.com, gitlab.com or bitbucket.org, so SlopCop does not measure it", repoURL)
	case repository.ID == "":
		return fmt.Errorf("%s is not in this workspace, so it has no code health yet. Its first `slopcop check` adds it", repository.FullName)
	}
	health, err := client.RepositoryHealth(cmd.Context(), repository.ID)
	if err != nil {
		return serviceFailure(cmd, err)
	}
	if opts.format == "json" {
		// The service's answer as it sent it, so a field this version does
		// not know still reaches a script.
		var indented bytes.Buffer
		if err := json.Indent(&indented, health.Raw, "", "  "); err != nil {
			return err
		}
		indented.WriteByte('\n')
		_, err := cmd.OutOrStdout().Write(indented.Bytes())
		return err
	}
	writeHealth(cmd.OutOrStdout(), health)
	return nil
}

// writeHealth prints the human format of `slopcop health`.
func writeHealth(out io.Writer, health service.Health) {
	table := tabwriter.NewWriter(out, 0, 0, 1, ' ', 0)
	fmt.Fprintf(table, "Repository:\t%s\n", report.Printable(health.Repository.FullName))
	fmt.Fprintf(table, "State:\t%s\n", healthStateText(health))
	if latest := health.Latest; latest != nil {
		fmt.Fprintf(table, "Measured:\t%s, commit %s, %d files\n", latest.Day, shortSHA(latest.CommitSHA), latest.Coverage.MeasuredFiles)
	}
	fmt.Fprintf(table, "Bands:\twatch at %s%% above the baseline, refactor at %s%%\n",
		formatHealthNumber(health.Bands.WatchPct), formatHealthNumber(health.Bands.RefactorPct))
	if floor := health.Floor; floor != nil {
		fmt.Fprintf(table, "Floor:\t%s points of complexity over the limit per file; watch at %s, refactor at %s, whatever the baseline\n",
			formatHealthNumber(floor.ComplexityPerFile), formatHealthNumber(floor.WatchAt), formatHealthNumber(floor.RefactorAt))
	}
	_ = table.Flush()

	if len(health.Metrics) > 0 {
		fmt.Fprintln(out)
		table = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "METRIC\tLATEST\tBASELINE\tCHANGE\tBAND")
		for _, metric := range health.Metrics {
			change := "-"
			if metric.ChangePct != nil {
				change = signedPercent(*metric.ChangePct)
			}
			band := "-"
			if metric.Band != nil {
				band = *metric.Band
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", healthMetricName(metric.Key), optionalNumber(metric.Latest), optionalNumber(metric.Baseline), change, band)
		}
		_ = table.Flush()
	}

	if len(health.Hotspots) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Hotspots, the files to start a refactor with:")
		table = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "RANK\tFILE\tCOMMITS (90 DAYS)\tDEPENDENTS\tFUNCTIONS OVER LIMIT\tCOMPLEXITY OVER LIMIT")
		for i, hotspot := range health.Hotspots {
			if i == listedHotspots {
				break
			}
			fmt.Fprintf(table, "%d\t%s\t%d\t%d\t%d\t%d\n", i+1, report.Printable(hotspot.Path), hotspot.Churn, hotspot.Dependents, hotspot.FunctionsOverThreshold, hotspot.ComplexityOverThreshold)
		}
		_ = table.Flush()
		if more := len(health.Hotspots) - listedHotspots; more > 0 {
			fmt.Fprintf(out, "%d more: slopcop health --format json lists them.\n", more)
		}
	}
}

// healthStateText says what a code health state means, for the State line.
func healthStateText(health service.Health) string {
	var text string
	switch health.State {
	case service.HealthNotMeasured:
		text = "not measured yet: the default branch is measured once a day where the workspace has code health switched on"
	case service.HealthNotSupported:
		text = "not supported: code health needs at least 10 source files that are not tests, examples or dependencies"
	case service.HealthBaseline:
		text = fmt.Sprintf("baseline, %d of %d measurements: no metric has a band until it is complete", health.BaselineSnapshots, health.BaselineSnapshotsNeeded)
	case service.HealthOK:
		text = fmt.Sprintf("ok: no metric is %s%% or more above its baseline", formatHealthNumber(health.Bands.WatchPct))
	case service.HealthWatch:
		text = "watch: " + healthBandReason(health)
	case service.HealthRefactor:
		text = "refactor: " + healthBandReason(health) + "; consider a refactor"
	default:
		text = health.State
	}
	if health.GatheringHistory {
		text += " (gathering history)"
	}
	return text
}

// healthBandReason says what put the repository in its watch or refactor
// band, by health.StateBasis: a metric past a band above its baseline, the
// complexity over the limit per file past the floor, or both. Each half
// names the band it gives itself, which with both can be lower than the
// state.
func healthBandReason(health service.Health) string {
	relativeBand := highestMetricBand(health.Metrics)
	if relativeBand == "" {
		relativeBand = health.State
	}
	relative := relativeReason(health.Bands, relativeBand)
	floorBand := health.State
	if health.Floor != nil && health.Floor.Band != "" {
		floorBand = health.Floor.Band
	}
	switch health.StateBasis {
	case service.HealthBasisAbsolute:
		if floor := floorReason(health.Floor, floorBand); floor != "" {
			return floor
		}
	case service.HealthBasisBoth:
		if floor := floorReason(health.Floor, floorBand); floor != "" {
			return relative + ", and " + floor
		}
	}
	return relative
}

// relativeReason says a metric is past band above its baseline.
func relativeReason(bands service.HealthBands, band string) string {
	pct := bands.WatchPct
	if band == service.HealthRefactor {
		pct = bands.RefactorPct
	}
	return fmt.Sprintf("a metric is %s%% or more above its baseline", formatHealthNumber(pct))
}

// highestMetricBand is the highest watch or refactor band of any metric,
// or "" when none is in one.
func highestMetricBand(metrics []service.HealthMetric) string {
	highest := ""
	for _, metric := range metrics {
		switch {
		case metric.Band == nil:
		case *metric.Band == service.HealthRefactor:
			return service.HealthRefactor
		case *metric.Band == service.HealthWatch:
			highest = service.HealthWatch
		}
	}
	return highest
}

// floorReason says that the repository's complexity per file is at or
// above the floor's threshold for band, or "" without a floor.
func floorReason(floor *service.HealthFloor, band string) string {
	if floor == nil {
		return ""
	}
	threshold := floor.WatchAt
	if band == service.HealthRefactor {
		threshold = floor.RefactorAt
	}
	return fmt.Sprintf("%s points of complexity over the limit per file, at or above the %s floor of %s",
		formatHealthNumber(floor.ComplexityPerFile), band, formatHealthNumber(threshold))
}

// healthMetricName is a metric's key in words.
func healthMetricName(key string) string {
	switch key {
	case "changeReachPct":
		return "change reach %"
	case "hotChangeReachPct":
		return "hot file change reach %"
	case "modulesInCycles":
		return "modules in cycles"
	case "functionsOverThreshold":
		return "functions over the complexity limit"
	default:
		return key
	}
}

func optionalNumber(value *float64) string {
	if value == nil {
		return "-"
	}
	return formatHealthNumber(*value)
}

func signedPercent(value float64) string {
	sign := "+"
	if value < 0 {
		sign = ""
	}
	return sign + formatHealthNumber(value) + "%"
}

// formatHealthNumber prints a whole number without decimals and any other
// with one.
func formatHealthNumber(value float64) string {
	text := strconv.FormatFloat(value, 'f', 1, 64)
	return strings.TrimSuffix(text, ".0")
}
