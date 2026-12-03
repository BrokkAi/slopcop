package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/BrokkAi/slopcop/internal/reposize"
	"github.com/BrokkAi/slopcop/internal/service"
	"github.com/BrokkAi/slopcop/internal/update"
)

// releaseLookupWait bounds asking whether a newer release is out, for a check
// the repository's config stopped. The check has already failed, so a slow
// answer only delays saying so.
const releaseLookupWait = 5 * time.Second

const (
	// configNeedsNewerCode is a check stopped by a config key this slopcop
	// does not read while a newer release is out, which is taken to have
	// added the key. It is retryable when this run installed that release.
	configNeedsNewerCode = "config_needs_newer_slopcop"
	// configUnknownKeyCode is the same stop with no newer release to explain
	// the key, or with no way to tell whether there is one.
	configUnknownKeyCode = "config_unknown_key"
)

// checkReleases is the running binary and the release server that a check
// stopped by the repository's config asks about a newer release. A test
// stands in for both.
var checkReleases = func() updateSource {
	// A binary that cannot name itself is sent to the install guide.
	executable, _ := update.Executable()
	return updateSource{executable: executable, latest: update.Latest, apply: update.Apply}
}

// unknownConfigKey is the failure of a check that reviews when the
// repository's [review] table has a key this slopcop does not read. A key a
// newer slopcop added looks the same as a misspelled one, and the config is
// read before anything is sent, so the service never gets to say a newer
// release is out: the check asks the release server itself.
//
// With a newer release out, a binary slopcop manages replaces itself and the
// command is run again by hand; any other is told the command that upgrades
// it. With none out, the key is misspelled. With notices turned off, a build
// that is not a release, or a lookup that fails, the failure says what it
// said before there was a lookup, and why slopcop cannot say more.
func unknownConfigKey(ctx context.Context, errOut io.Writer, unknown *reposize.UnknownKeyError, version string, source updateSource) *service.Error {
	fail := func(code, message, remedy string, retryable bool) *service.Error {
		return &service.Error{Body: service.ErrorBody{Code: code, Message: message, Remedy: remedy, Retryable: retryable}}
	}
	cannotTell := func(why string) *service.Error {
		return fail(configUnknownKeyCode, unknown.Error()+".", why+" If the key is misspelled, correct it.", false)
	}
	if os.Getenv(update.DisableEnv) != "" {
		return cannotTell(fmt.Sprintf("slopcop did not look for a newer release, since $%s is set; `slopcop update --check` looks.", update.DisableEnv))
	}
	if !update.IsRelease(version) {
		return cannotTell(fmt.Sprintf("slopcop did not look for a newer release, since this build (%s) is not a release.", version))
	}
	lookup, cancel := context.WithTimeout(ctx, releaseLookupWait)
	latest, err := source.latest(lookup)
	cancel()
	if err != nil {
		return cannotTell(fmt.Sprintf("slopcop could not tell whether a newer release is out (%v); `slopcop update --check` asks again.", err))
	}
	if !update.Newer(latest, version) {
		return fail(configUnknownKeyCode,
			fmt.Sprintf("%s. No release is newer than this slopcop (%s), so none added the key: it is misspelled.", unknown.Statement(), version),
			"Correct or remove the key, then run the same command again.", false)
	}
	message := fmt.Sprintf("%s. slopcop %s is out (you have %s) and may have added the key.", unknown.Statement(), latest, version)
	// A pre-release is named but never installed by itself.
	if update.SelfUpdates(source.executable, version) && update.IsRelease(latest) {
		// Said first, so a caller waiting on the process knows what it
		// waits for.
		fmt.Fprintf(errOut, "slopcop: the repository's config has a key this slopcop does not read; updating from %s to %s...\n", version, latest)
		download, cancel := context.WithTimeout(ctx, updateWait)
		err := source.apply(download, latest, source.executable)
		cancel()
		if err == nil {
			return fail(configNeedsNewerCode,
				fmt.Sprintf("%s. slopcop %s is out and may have added the key, so slopcop updated itself from %s to it.", unknown.Statement(), latest, version),
				fmt.Sprintf("Run the same command again; it runs %s.", latest), true)
		}
		message += fmt.Sprintf(" Updating to it failed: %v.", err)
	}
	return fail(configNeedsNewerCode, message, "Upgrade, then run the same command again: "+upgradeWith(source.executable), false)
}
