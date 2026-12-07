package review

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// installs keeps two starts of one npx package from installing it at once.
// npx installs a package list it has not cached into a folder named after the
// list, and two installs of the same list at once can leave that folder
// broken. Installs of different lists write to separate folders and to npm's
// content cache, which is safe to share, so they never wait on each other. A
// command whose package npxPackage cannot tell waits for every other start,
// and every other start waits for it.
var installs installGate

// installGate is the set of npx packages between launch and initialize.
type installGate struct {
	mu   sync.Mutex
	held map[string]bool
	// changed, when not nil, is closed the next time a start leaves.
	changed chan struct{}
}

// enterInstall waits until no other adapter of argv's npx package is between
// its launch and its ACP initialize reply, when npx installs the package if it
// is missing. It returns the function that lets the next one in, which may be
// called more than once. A command that is not npx needs no gate. The wait
// ends early when ctx is done. An installed adapter answers initialize within
// a second or two, so this is all a second start of a cached package waits;
// telling from npm's cache whether a package is installed would depend on
// npm settings slopcop cannot see.
func enterInstall(ctx context.Context, argv []string) (func(), error) {
	key := npxPackage(argv)
	if key == "" {
		return func() {}, nil
	}
	return installs.enter(ctx, key)
}

func (g *installGate) enter(ctx context.Context, key string) (func(), error) {
	for {
		g.mu.Lock()
		free := !g.held[key] && !g.held[unknownPackage] && (key != unknownPackage || len(g.held) == 0)
		if free {
			if g.held == nil {
				g.held = map[string]bool{}
			}
			g.held[key] = true
			g.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { g.leave(key) }) }, nil
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func (g *installGate) leave(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.held, key)
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// unknownPackage is npxPackage's key for an npx command whose packages it
// cannot tell.
const unknownPackage = "\x00npx"

// npxPackage names the package an npx command runs, "" for a command that is
// not npx or npm exec, or unknownPackage. It reads only the two shapes
// slopcop's own adapter commands take, `npx [--yes] <package> [args...]`,
// where npx hands everything after the package to it, and
// `npx --yes -p <package> -c <command>`. npm reads options anywhere and some
// take values, so any other npx or npm exec command is unknownPackage rather
// than a guess that could let two installs of one package overlap.
func npxPackage(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	name := strings.ToLower(filepath.Base(argv[0]))
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".cmd"), ".exe")
	args := argv[1:]
	switch name {
	case "npx":
	case "npm":
		if slices.ContainsFunc(args, func(a string) bool { return a == "exec" || a == "x" }) {
			return unknownPackage
		}
		return ""
	default:
		return ""
	}
	if len(args) == 5 && args[0] == "--yes" && args[1] == "-p" && !strings.HasPrefix(args[2], "-") && args[3] == "-c" {
		return args[2]
	}
	if len(args) > 0 && (args[0] == "--yes" || args[0] == "-y") {
		args = args[1:]
	}
	if len(args) > 0 && args[0] != "" && !strings.HasPrefix(args[0], "-") {
		return args[0]
	}
	return unknownPackage
}

// protectMu keeps two adapters from locking the same node_modules folders
// above npx at once; the folders are shared by every npx package.
var protectMu sync.Mutex

// protectCommand is protectCommandParents, one adapter at a time.
func protectCommand(path string) error {
	protectMu.Lock()
	defer protectMu.Unlock()
	return protectCommandParents(path)
}
