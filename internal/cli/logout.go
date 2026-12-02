package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrokkAi/slopcop/internal/config"
	"github.com/BrokkAi/slopcop/internal/service"
)

// revokeTimeout bounds asking one service to revoke a token, so a service
// that does not answer cannot keep a logout from forgetting it.
const revokeTimeout = 15 * time.Second

// revokeLogin asks the service at serviceURL to revoke token. Tests replace it.
var revokeLogin = revokeOnService

func revokeOnService(ctx context.Context, serviceURL, token, version string) error {
	client, err := service.New(serviceURL, token, "slopcop/"+version, revokeTimeout)
	if err != nil {
		return err
	}
	// No redirect is followed, so the token goes only to the origin it was
	// stored under.
	return client.BestEffort(revokeTimeout).RevokeToken(ctx)
}

func newLogoutCommand(serviceURL *string, version string) *cobra.Command {
	all := false
	command := &cobra.Command{
		Use:   "logout",
		Short: "Revoke and forget the stored credential for a service",
		Long: `Revoke the credential stored for one service on that service, then
forget it: the one --service or $SLOPCOP_SERVICE names, else the default.
Logins to other services stay. Pass --all to revoke and forget every stored
credential.

The credential is forgotten on this machine even when the service cannot be
reached or cannot revoke it; logout then says so, and the credential keeps
working until it expires or you revoke it from the website.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			// Each credential goes only to the service it is stored under.
			revocations := map[string]string{}
			var forgotten []string
			if all {
				forgotten = cfg.SignedIn()
				for _, origin := range forgotten {
					revocations[origin] = serviceAt(cfg, *serviceURL, origin)
				}
			} else {
				target := resolveServiceURL(cfg, *serviceURL)
				origin := config.Origin(target)
				if _, stored := cfg.Logins[origin]; !stored {
					fmt.Fprintf(out, "slopcop: no stored credential for %s\n", origin)
					return nil
				}
				forgotten = []string{origin}
				revocations[origin] = target
			}
			if len(forgotten) == 0 {
				fmt.Fprintln(out, "slopcop: no stored credential")
				return nil
			}
			for _, origin := range forgotten {
				token := strings.TrimSpace(cfg.Logins[origin].Token)
				if token == "" {
					continue
				}
				if err := revokeLogin(cmd.Context(), revocations[origin], token, version); err != nil {
					unrevoked(cmd.ErrOrStderr(), origin, err)
				}
			}
			for _, origin := range forgotten {
				cfg.Forget(origin)
			}
			if _, err := config.Save(cfg); err != nil {
				return err
			}
			fmt.Fprintf(out, "slopcop: logged out of %s\n", strings.Join(forgotten, ", "))
			return nil
		},
	}
	command.Flags().BoolVar(&all, "all", false, "revoke and forget the credential for every service")
	return command
}

// serviceAt is the service URL to revoke origin's login at: a configured URL
// on that origin (--service, $SLOPCOP_SERVICE or the default), which keeps a
// service served under a path, else the origin itself. Only the origin's
// own URLs are candidates, so the token never leaves it.
func serviceAt(cfg config.Config, serviceFlag, origin string) string {
	for _, candidate := range []string{resolveServiceURL(cfg, serviceFlag), cfg.DefaultService()} {
		if config.Origin(candidate) == origin {
			return candidate
		}
	}
	return origin
}

// unrevoked says a credential was forgotten here but may still work.
func unrevoked(stderr io.Writer, origin string, err error) {
	fmt.Fprintf(stderr, "slopcop: could not revoke the token on %s (%s); it is removed from this machine, but works until it expires unless you revoke it on the website\n",
		origin, revokeFailure(err))
}

// revokeFailure is a short reason, without the service's remedy.
func revokeFailure(err error) string {
	var serviceError *service.Error
	if errors.As(err, &serviceError) {
		if serviceError.StatusCode != 0 {
			return fmt.Sprintf("HTTP %d", serviceError.StatusCode)
		}
		return serviceError.Body.Message
	}
	return err.Error()
}
