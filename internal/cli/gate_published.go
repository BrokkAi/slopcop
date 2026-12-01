package cli

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/gitx"
)

// publishedPushOptions are the git push options that change neither what a
// push sends nor where: --all, --tags, --follow-tags, --mirror, --force and
// the rest are left to the ordinary gate.
var publishedPushOptions = map[string]bool{
	"-n": true, "--dry-run": true, "-q": true, "--quiet": true, "-v": true, "--verbose": true,
	"--atomic": true, "--porcelain": true, "--progress": true, "--no-progress": true,
}

// lsRemoteTimeout bounds the one network call the gate makes, so a remote
// that does not answer blocks the push as before rather than hanging it.
const lsRemoteTimeout = 20 * time.Second

// pushesOnlyPublished reports whether a command line is a single git push,
// run in dir, whose every refspec names a commit the remote it pushes to
// already has. Such a push adds no content to the remote, as when a release
// sends a commit already on main to a deploy branch, so HEAD's tree is not
// what it publishes and the gate has nothing to judge.
//
// It reads only the plainest form: one command, `git [-C dir] push [options]
// <remote> <src>:<dst>...`, with no expansion, redirection, assignment or
// force (+), to a configured remote. What the remote has comes from each URL
// the push goes to (ls-remote of every push URL),
// not from local remote-tracking refs, which a command line
// can write. Anything else, and any error, returns false and leaves the push
// to the ordinary gate.
func pushesOnlyPublished(dir, command string) bool {
	cmds, err := parseShell(command, false)
	if err != nil || len(cmds) != 1 {
		return false
	}
	cmd := cmds[0]
	if cmd.pipe || cmd.unsure || cmd.bypass || len(cmd.assigns) > 0 || len(cmd.redirs) > 0 ||
		len(cmd.heredocs) > 0 || len(cmd.hereStrings) > 0 || len(cmd.words) == 0 ||
		cmd.name() != "git" || cmd.byUnknownPath() {
		return false
	}
	for _, d := range cmd.dyn {
		if d {
			return false
		}
	}
	args := cmd.args().vals
	i := 0
	// -C is the only global option allowed; pushTargets has already
	// resolved it into dir.
	for i+1 < len(args) && args[i] == "-C" {
		i += 2
	}
	if i >= len(args) || args[i] != "push" {
		return false
	}
	var positional []string
	for _, a := range args[i+1:] {
		switch {
		case a == "--":
			return false
		case strings.HasPrefix(a, "-"):
			if !publishedPushOptions[a] {
				return false
			}
		default:
			positional = append(positional, a)
		}
	}
	// A remote and at least one explicit refspec; `git push origin` alone
	// sends whatever push.default picks.
	if len(positional) < 2 {
		return false
	}
	remote, refspecs := positional[0], positional[1:]
	var sources []string
	for _, spec := range refspecs {
		src, dst, ok := strings.Cut(spec, ":")
		// src may be any commit expression (HEAD, a SHA, main~2); git
		// resolves it as rev-parse does. A glob or a forced (+) spec is not
		// read here.
		if !ok || src == "" || dst == "" || strings.HasPrefix(src, "+") || strings.Contains(spec, "*") {
			return false
		}
		out, err := gitx.RunBytes(dir, asPushed(), "rev-parse", "--verify", "--quiet", "--end-of-options", src+"^{commit}")
		commit := strings.TrimSpace(string(out))
		if err != nil || commit == "" {
			return false
		}
		sources = append(sources, commit)
	}
	// Only a configured remote: a literal URL may be rewritten by a
	// pushInsteadOf that ls-remote does not apply. get-url --push --all
	// gives every URL the push goes to, rewrites applied.
	urls, err := gitx.Run(dir, "remote", "get-url", "--push", "--all", "--", remote)
	if err != nil || urls == "" {
		return false
	}
	for url := range strings.SplitSeq(urls, "\n") {
		if !hasCommits(dir, url, sources) {
			return false
		}
	}
	return true
}

// hasCommits reports whether the repository at url holds every commit in
// sources.
func hasCommits(dir, url string, sources []string) bool {
	lacks, ok := lacksCommits(dir, url, sources)
	return ok && len(lacks) == 0
}

// lacksCommits lists the commits in sources the repository at url does not
// hold, from one look at it; ok is false when it cannot tell.
func lacksCommits(dir, url string, sources []string) (map[string]bool, bool) {
	tips, ok := remoteTips(dir, url)
	if !ok {
		return nil, false
	}
	lacks := map[string]bool{}
	if len(tips) == 0 {
		for _, s := range sources {
			lacks[s] = true
		}
		return lacks, true
	}
	// rev-list prints a commit reachable from the sources and from no tip
	// the remote has, and stops at the first (-n1), so it prints nothing
	// only when the remote has every source. A tip missing locally hides
	// nothing it reaches, so a source only it reaches is printed and the
	// push is left to the gate. Where something is missing, each source is
	// asked on its own, against the same tips.
	missing := func(srcs []string) (bool, bool) {
		var in strings.Builder
		for _, s := range srcs {
			in.WriteString(s + "\n")
		}
		for _, t := range tips {
			in.WriteString("^" + t + "\n")
		}
		out, err := gitx.RunInput(dir, asPushed(), []byte(in.String()), "rev-list", "-n1", "--ignore-missing", "--stdin")
		return strings.TrimSpace(string(out)) != "", err == nil
	}
	some, ok := missing(sources)
	if !ok {
		return nil, false
	}
	if !some {
		return lacks, true
	}
	if len(sources) == 1 {
		lacks[sources[0]] = true
		return lacks, true
	}
	for _, s := range sources {
		one, ok := missing([]string{s})
		if !ok {
			return nil, false
		}
		if one {
			lacks[s] = true
		}
	}
	return lacks, true
}

// asPushed is the environment for reading objects as push sends them: a
// local replace ref or graft could swap a tag's target or join an
// unpublished commit to a published one, and pack transfer ignores both.
func asPushed() []string {
	return append(os.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)
}

// remoteTips lists the commits at the branches and tags of the repository
// at url.
func remoteTips(dir, url string) ([]string, bool) {
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, false
	}
	// get-url has already applied the rewrites; ls-remote would apply
	// insteadOf again and could ask a different repository than the push
	// reaches. A URL that would be rewritten once more is not read.
	if asked, err := gitx.Run(dir, "ls-remote", "--get-url", "--", url); err != nil || asked != url {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), lsRemoteTimeout)
	defer cancel()
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := gitx.RunContext(ctx, dir, env, "ls-remote", "--heads", "--tags", "--", url)
	if err != nil {
		return nil, false
	}
	var tips []string
	for line := range strings.SplitSeq(out, "\n") {
		if sha, _, ok := strings.Cut(line, "\t"); ok && sha != "" {
			tips = append(tips, sha)
		}
	}
	return tips, true
}
