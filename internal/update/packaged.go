package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Channel is how a slopcop binary was installed, judged by where it lives and
// what the package manager left there.
type Channel int

const (
	// Unmanaged is a binary from the install script, a release archive, or
	// a build of one's own: no package manager owns it.
	Unmanaged Channel = iota
	// NPX is a copy npx fetched into its cache for one run.
	NPX
	// NPM is a global npm install of @brokkai/slopcop.
	NPM
	// NPMProject is @brokkai/slopcop installed as a project's dependency,
	// whose version the project pins.
	NPMProject
	// Pipx is a pipx install of brokk-slopcop, or a copy in the environment
	// pipx made for another tool.
	Pipx
	// UV is a `uv tool` install of brokk-slopcop, or a copy in the
	// environment uv made for another tool.
	UV
	// Pip is a pip install of brokk-slopcop into some Python environment.
	Pip
)

// PythonEnv is set by the PyPI launcher to the interpreter that runs it, so
// a pip install is upgraded by the Python that owns it.
const PythonEnv = "SLOPCOP_PYTHON"

// launcherPython is the interpreter the PyPI launcher named. It is taken out
// of the environment as the process starts, so a program slopcop runs, which
// may be another slopcop, never inherits this one's.
var launcherPython = takeEnv(PythonEnv)

func takeEnv(name string) string {
	value := os.Getenv(name)
	_ = os.Unsetenv(name)
	return value
}

// ChannelOf reports the channel the binary at executable was installed
// through.
func ChannelOf(executable string) Channel {
	// Backslashes are Windows separators; a Unix path almost never has one.
	path := strings.ToLower(strings.ReplaceAll(executable, `\`, "/"))
	switch {
	case strings.Contains(path, "/_npx/") && strings.Contains(path, "/node_modules/@brokkai/slopcop/"):
		return NPX
	case strings.Contains(path, "/node_modules/@brokkai/slopcop/"):
		if nodeModules, ok := npmNodeModules(executable); ok {
			if _, global := npmGlobalPrefix(executable); !global || isProjectInstall(nodeModules) {
				return NPMProject
			}
		}
		return NPM
	case strings.Contains(path, "/brokk_slopcop/_bin/"):
		return pythonChannel(executable, path)
	default:
		return Unmanaged
	}
}

// pythonChannel tells the pipx, uv and pip installs of brokk-slopcop apart.
// pipx and uv each leave a file of their own in the environment they make,
// which names the tool wherever $PIPX_HOME or $UV_TOOL_DIR put it, and still
// does once that variable is unset. The environment may be another tool's
// that slopcop was added to: see hostEnvironment. Without such a file path,
// which is executable in lower case with forward slashes, is judged by the
// tools' default folders.
func pythonChannel(executable, path string) Channel {
	if env, ok := pythonEnvironment(executable); ok {
		switch {
		case isFile(filepath.Join(env, uvReceiptFile)):
			return UV
		case isFile(filepath.Join(env, pipxMetadata)):
			return Pipx
		}
	}
	switch {
	case strings.Contains(path, "/pipx/"):
		return Pipx
	case strings.Contains(path, "/uv/tools/"):
		return UV
	default:
		return Pip
	}
}

// pythonEnvironment is the root of the virtual environment or Python install
// whose site-packages holds the binary at executable:
// <root>/lib/pythonX.Y/site-packages/brokk_slopcop/_bin/slopcop, or
// <root>\Lib\site-packages\brokk_slopcop\_bin\slopcop.exe on Windows.
func pythonEnvironment(executable string) (string, bool) {
	site := pipSitePackages(executable)
	if !strings.EqualFold(filepath.Base(site), "site-packages") {
		return "", false
	}
	lib := filepath.Dir(site)
	if strings.HasPrefix(filepath.Base(lib), "python") {
		lib = filepath.Dir(lib)
	}
	return filepath.Dir(lib), true
}

// PackageUpgrade is the command that installs release tag over the binary at
// executable through the package manager that installed it, as a program and
// its arguments. npm and pip are pinned to tag, so a registry that lags
// cannot install an older build. A pip install is upgraded by the Python that
// owns it, and an error says when that Python cannot be found. A copy in
// another pipx or uv tool's environment is upgraded without that tool, or an
// error says how.
func PackageUpgrade(executable, tag string) ([]string, error) {
	parsed, ok := parse(tag)
	if !ok {
		return nil, fmt.Errorf("%q is not a release version", tag)
	}
	release := strings.TrimPrefix(parsed.String(), "v")
	switch ChannelOf(executable) {
	case NPM:
		argv := []string{"npm", "install", "--global"}
		if prefix, ok := npmGlobalPrefix(executable); ok {
			// The prefix that holds this binary, which need not be the one
			// the npm on PATH installs to by default.
			argv = append(argv, "--prefix", prefix)
		}
		return append(argv, "@brokkai/slopcop@"+release), nil
	case NPMProject:
		return nil, fmt.Errorf("this slopcop is a dependency of the project with %s, which pins its version. Upgrade it there: npm install @brokkai/slopcop@%s", executable, release)
	case Pipx:
		if env, ok := hostEnvironment(executable); ok {
			return hostedPipxUpgrade(env, pipSitePackages(executable), release)
		}
		return toolCommand(executable, pipxHome, []string{"pipx", "upgrade", pipxName(executable)}, "Upgrade", "upgrade")
	case UV:
		if env, ok := hostEnvironment(executable); ok {
			return hostedUVUpgrade(env, pipSitePackages(executable), release)
		}
		return toolCommand(executable, uvHome, []string{"uv", "tool", "upgrade", pypiPackage}, "Upgrade", "upgrade")
	case Pip:
		return pipUpgrade(executable, release)
	default:
		return nil, errors.New("no package manager installed " + executable)
	}
}

// MissingFrom names the registry that does not have release tag yet, judged
// from what the package manager that upgrades the binary at executable wrote
// to stderr as it failed. It is "" for any other failure. pipx and uv upgrade
// slopcop's own install to whatever PyPI has, so they fail this way only for
// a copy in another tool's environment, where the release is named.
func MissingFrom(executable, tag, stderr string) string {
	release := strings.TrimPrefix(tag, "v")
	switch ChannelOf(executable) {
	case NPM:
		// The full stop matters: with npm's before or min-release-age setting
		// the line goes on "with a date before", and the version may be there.
		if strings.Contains(stderr, "No matching version found for @brokkai/slopcop@"+release+".") {
			return "npm"
		}
	case Pip:
		// pip says the same when it cannot reach the index, but then it has
		// found no versions at all.
		if strings.Contains(stderr, "No matching distribution found for brokk-slopcop=="+release) &&
			!strings.Contains(stderr, "(from versions: none)") {
			return "PyPI"
		}
	case Pipx, UV:
		// uv's words or, through pipx, pip's, which either may wrap.
		said := strings.Join(strings.Fields(stderr), " ")
		if strings.Contains(said, "there is no version of brokk-slopcop=="+release+" ") ||
			strings.Contains(said, "No matching distribution found for brokk-slopcop=="+release) &&
				!strings.Contains(said, "(from versions: none)") {
			return "PyPI"
		}
	}
	return ""
}

// npmNodeModules finds the node_modules directory that holds the
// @brokkai/slopcop package the binary at executable belongs to.
func npmNodeModules(executable string) (string, bool) {
	for dir := filepath.Dir(executable); filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		scope := filepath.Dir(dir)
		if strings.EqualFold(filepath.Base(dir), "slopcop") && strings.EqualFold(filepath.Base(scope), "@brokkai") &&
			strings.EqualFold(filepath.Base(filepath.Dir(scope)), "node_modules") {
			return filepath.Dir(scope), true
		}
	}
	return "", false
}

// isProjectInstall reports whether nodeModules belongs to a project rather
// than a global prefix: a package.json sits beside it, or it has the .bin
// shim npm writes for a project's dependency. A global install has neither.
func isProjectInstall(nodeModules string) bool {
	if isFile(filepath.Join(filepath.Dir(nodeModules), "package.json")) {
		return true
	}
	for _, name := range []string{"slopcop", "slopcop.cmd", "slopcop.ps1"} {
		if _, err := os.Lstat(filepath.Join(nodeModules, ".bin", name)); err == nil {
			return true
		}
	}
	return false
}

// npmGlobalPrefix is the npm prefix a global install lives under:
// <prefix>/lib/node_modules on Unix, <prefix>\node_modules on Windows, with
// npm's slopcop shim in the prefix. Any other layout is not taken for a
// global install, so slopcop never upgrades an install it is unsure of.
func npmGlobalPrefix(executable string) (string, bool) {
	nodeModules, ok := npmNodeModules(executable)
	if !ok {
		return "", false
	}
	parent := filepath.Dir(nodeModules)
	if filepath.Separator == '\\' {
		// <prefix>\node_modules, with the slopcop.cmd shim npm writes for a
		// global install in <prefix>.
		return parent, isFile(filepath.Join(parent, "slopcop.cmd"))
	}
	// <prefix>/lib/node_modules, with the link npm writes for a global
	// install in <prefix>/bin.
	prefix := filepath.Dir(parent)
	if filepath.Base(parent) != "lib" {
		return "", false
	}
	_, err := os.Lstat(filepath.Join(prefix, "bin", "slopcop"))
	return prefix, err == nil
}

// ownerPython finds the interpreter of the environment a pip-installed binary
// lives in: the one the launcher named, or else the one beside the
// site-packages directory that holds the binary, as a virtual environment or
// a Python install lays it out.
func ownerPython(executable string) (string, bool) {
	if launcherPython != "" && isFile(launcherPython) {
		return launcherPython, true
	}
	prefix, ok := pythonEnvironment(executable)
	if !ok {
		return "", false
	}
	var candidates []string
	if versioned := filepath.Base(filepath.Dir(pipSitePackages(executable))); strings.HasPrefix(versioned, "python") {
		// lib/pythonX.Y, whose name is the interpreter's.
		bin := filepath.Join(prefix, "bin")
		candidates = []string{filepath.Join(bin, versioned), filepath.Join(bin, "python3"), filepath.Join(bin, "python")}
	} else {
		candidates = []string{filepath.Join(prefix, "Scripts", "python.exe"), filepath.Join(prefix, "python.exe")}
	}
	for _, candidate := range candidates {
		if isFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// probeWait bounds a query of a package manager or Python about where it
// installs.
const probeWait = 30 * time.Second

// probe runs argv and returns what it printed, trimmed. A test stands in for
// it, so no real package manager runs.
var probe = func(argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	return strings.TrimSpace(string(out)), err
}

// installPathsScript prints where `python -m pip install` puts a package
// (site: purelib and platlib) and where `--user` does (user: empty when the
// user site is off, as in a virtual environment). pip's own scheme is asked
// first, since on some distributions' Pythons it differs from sysconfig's,
// and sysconfig's stands in when pip's internals cannot be read. configured
// names pip settings that send an install elsewhere (target, prefix or
// root, from pip's config files or PIP_* variables); a user setting needs
// no check, since the command always says --user or --no-user. It runs with
// slopcop's environment, as pip will, so $PYTHONUSERBASE counts.
const installPathsScript = `import json, site, sysconfig
paths = sysconfig.get_paths()
found = {"site": [paths["purelib"], paths["platlib"]], "user": site.getusersitepackages() if site.ENABLE_USER_SITE else "", "configured": []}
try:
    from pip._internal.locations import get_scheme
    scheme = get_scheme("brokk-slopcop")
    found["site"] = [scheme.purelib, scheme.platlib]
    if found["user"]:
        found["user"] = get_scheme("brokk-slopcop", user=True).purelib
except Exception:
    pass
try:
    from pip._internal.configuration import Configuration
    config = Configuration(isolated=False)
    config.load()
    def redirects(key, value):
        # pip install reads [global], [install] and PIP_* variables.
        section, _, name = key.rpartition(".")
        return section in (":env:", "global", "install") and name in ("target", "prefix", "root") and str(value).strip() != ""
    settings = {}
    for key, value in config.items():
        # Newer pip groups the settings by where they came from.
        settings.update(value if isinstance(value, dict) else {key: value})
    found["configured"] = sorted({"PIP_" + key[6:].upper() if key.startswith(":env:.") else key for key, value in settings.items() if redirects(key, value)})
except Exception:
    pass
print(json.dumps(found))`

// pipScope is where the owning Python's pip installs, compared with site,
// the site-packages folder that holds this copy.
type pipScope int

const (
	// pipUser is the user site: pip needs --user to reach this copy.
	pipUser pipScope = iota
	// pipSite is the Python's own site-packages: pip needs --no-user.
	pipSite
	// pipElsewhere is a folder pip does not install into, as with pip install
	// --target or $PYTHONPATH: pip would act on another copy.
	pipElsewhere
)

// pipScopeOf asks python where its pip installs and places site in it.
// configured names pip settings that send an install elsewhere, which an
// install heeds and an uninstall does not. err says the Python could not be
// asked.
func pipScopeOf(python, site string) (scope pipScope, configured []string, err error) {
	printed, err := probe([]string{python, "-c", installPathsScript})
	var paths struct {
		Site       []string `json:"site"`
		User       string   `json:"user"`
		Configured []string `json:"configured"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(printed), &paths)
	}
	if err != nil {
		return pipElsewhere, nil, err
	}
	switch {
	case paths.User != "" && sameDir(paths.User, site):
		return pipUser, paths.Configured, nil
	case slices.ContainsFunc(paths.Site, func(dir string) bool { return sameDir(dir, site) }):
		return pipSite, paths.Configured, nil
	default:
		return pipElsewhere, paths.Configured, nil
	}
}

// pipSitePackages is the site-packages folder that holds the pip-installed
// binary at executable.
func pipSitePackages(executable string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(executable)))
}

// pipUpgrade is the pip command that upgrades the copy at executable: the
// owning Python's pip, with --user for the user site. The Python is asked
// where it installs, and a copy anywhere else, such as one installed with
// --target and run through $PYTHONPATH, or a user site that $PYTHONUSERBASE
// no longer names, gets no command: pip would install another copy.
func pipUpgrade(executable, release string) ([]string, error) {
	pkg := "brokk-slopcop==" + release
	python, ok := ownerPython(executable)
	if !ok {
		return nil, fmt.Errorf("cannot tell which Python owns %s. Upgrade with that Python: python -m pip install --upgrade %s", executable, pkg)
	}
	site := pipSitePackages(executable)
	// What to run by hand when pip's own folders cannot be checked: replace
	// the copy where it is.
	inPlace := CommandLine([]string{python, "-m", "pip", "install", "--upgrade", "--no-user", "--target", site, pkg})
	scope, configured, err := pipScopeOf(python, site)
	if err != nil {
		return nil, fmt.Errorf("cannot ask %s where pip installs (%v), so slopcop does not run pip. Upgrade the copy at %s by hand: %s", python, err, executable, inPlace)
	}
	if len(configured) > 0 {
		// pip's settings, not the command, would decide where it installs.
		// The command by hand needs them cleared too: pip refuses --target
		// beside a prefix.
		return nil, fmt.Errorf("pip's settings (%s) choose where %s -m pip installs, so slopcop does not run it. Clear them, then upgrade the copy at %s by hand: %s", strings.Join(configured, ", "), python, executable, inPlace)
	}
	argv := []string{python, "-m", "pip", "install", "--upgrade"}
	switch scope {
	case pipUser:
		// Installed with --user: without it, a Python that may also write
		// its own site-packages would upgrade a copy there.
		argv = append(argv, "--user")
	case pipSite:
		// --no-user overrides a user setting, and stops pip installing into
		// the user site when site-packages is not writable: then it fails,
		// and the command is named to run with the permissions it needs.
		argv = append(argv, "--no-user")
	default:
		return nil, fmt.Errorf("this slopcop is in %s, where %s -m pip does not install (as with pip install --target, or $PYTHONPATH), so pip would upgrade another copy. Upgrade it where it is: %s", site, python, inPlace)
	}
	return append(argv, pkg), nil
}

// toolHome says how to find the home a pipx or uv tool install lives in.
type toolHome struct {
	name  string   // the tool, as named in messages
	env   string   // the variable that sets its home
	query []string // prints the home the tool uses here
	// home finds the home from a virtual environment the tool made, and
	// whether the layout is the tool's.
	home func(venv string) (string, bool)
}

// pipxHome finds the pipx home: <home>/venvs/<tool>.
var pipxHome = toolHome{
	name: "pipx", env: "PIPX_HOME", query: []string{"pipx", "environment", "--value", "PIPX_HOME"},
	home: func(venv string) (string, bool) {
		venvs := filepath.Dir(venv)
		return filepath.Dir(venvs), strings.EqualFold(filepath.Base(venvs), "venvs")
	},
}

// uvHome finds the uv tool directory: <dir>/<tool>.
var uvHome = toolHome{
	name: "uv", env: "UV_TOOL_DIR", query: []string{"uv", "tool", "dir"},
	home: func(venv string) (string, bool) { return filepath.Dir(venv), true },
}

// usesAnother is the home the tool uses here when that is not home, and ""
// when it is, or when the tool cannot say and no variable does.
func (tool toolHome) usesAnother(home string) string {
	configured, err := probe(tool.query)
	if err != nil || configured == "" {
		// An older tool that cannot say: the variable, when set, is its
		// home, and otherwise its default is taken to be.
		configured = os.Getenv(tool.env)
	}
	if configured == "" || sameDir(configured, home) {
		return ""
	}
	return configured
}

// byHand is argv as a command to paste that acts on the environment venv,
// with the tool's home set when the tool uses another here.
func (tool toolHome) byHand(venv string, argv []string) string {
	if home, ok := tool.home(venv); ok && tool.usesAnother(home) != "" {
		return envCommandLine([]string{tool.env + "=" + home}, argv, runtime.GOOS)
	}
	return CommandLine(argv)
}

// command is argv when the home that holds the environment venv is the one
// the tool uses here. When it is another, argv would act on a different copy,
// so the error names the command with venv's own home set instead. verb,
// capitalized and not, says what argv does.
func (tool toolHome) command(venv string, argv []string, verb, does string) ([]string, error) {
	home, ok := tool.home(venv)
	if !ok {
		return nil, fmt.Errorf("cannot tell which %s home holds %s. %s it with %s by hand: %s", tool.name, venv, verb, tool.name, CommandLine(argv))
	}
	if configured := tool.usesAnother(home); configured != "" {
		return nil, fmt.Errorf("this slopcop is in the %s home %s, but %s here uses %s, so it would %s another copy. %s it in its own home: %s",
			tool.name, home, tool.name, configured, does, verb, envCommandLine([]string{tool.env + "=" + home}, argv, runtime.GOOS))
	}
	return argv, nil
}

// toolCommand is tool.command for the environment pipx or uv made for the
// slopcop at executable.
func toolCommand(executable string, tool toolHome, argv []string, verb, does string) ([]string, error) {
	if env, ok := pythonEnvironment(executable); ok && ownsEnvironment(env) {
		return tool.command(env, argv, verb, does)
	}
	for dir := filepath.Dir(executable); filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if strings.EqualFold(filepath.Base(dir), pypiPackage) {
			return tool.command(dir, argv, verb, does)
		}
	}
	return nil, fmt.Errorf("cannot tell which %s home holds %s. %s it with %s by hand: %s", tool.name, executable, verb, tool.name, CommandLine(argv))
}

// pipxName is the name pipx knows slopcop's own environment by, which a
// pipx install --suffix makes longer than the package's.
func pipxName(executable string) string {
	if env, ok := pythonEnvironment(executable); ok && ownsEnvironment(env) {
		return filepath.Base(env)
	}
	return pypiPackage
}

// sameDir reports whether a and b are the same existing directory, however
// each is spelled: through a link, or in another case.
func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// asidePrefix starts the name of a running binary moved out of a package's
// way.
const asidePrefix = ".slopcop-replaced-"

// ReleaseRunning lets a package manager replace the binary at executable
// while it runs. Windows refuses to delete or overwrite a running program's
// file but lets it be renamed, so there it is moved out of the package
// first; elsewhere nothing needs doing. env is what to add to the package
// manager's environment. finish puts the binary back when the upgrade did
// not succeed and left nothing in its place, and clears up.
func ReleaseRunning(executable string) (env []string, finish func(upgraded bool), err error) {
	env, _, finish, err = ReleaseRunningAside(executable)
	return env, finish, err
}

// ReleaseRunningAside is ReleaseRunning that also names where the running
// binary was moved, or "" where it stayed. An upgrade leaves that copy for
// the next one to clear; an uninstall, which has no next run, names it.
func ReleaseRunningAside(executable string) (env []string, aside string, finish func(upgraded bool), err error) {
	if runtime.GOOS != "windows" {
		return nil, "", func(bool) {}, nil
	}
	aside, restore, err := moveAside(executable, os.TempDir(), outsidePackage(executable))
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() {}
	if ChannelOf(executable) == Pip {
		env, cleanup = pipTempOnVolume(executable)
	}
	return env, aside, func(upgraded bool) {
		if !upgraded {
			restore()
		}
		cleanup()
	}, nil
}

// pipTempPrefix starts the name of the temporary directory pip is given
// beside the package.
const pipTempPrefix = ".slopcop-pip-temp-"

// pipTempOnVolume gives pip a temporary directory on the binary's own
// volume. pip's Scripts\slopcop.exe launcher is running while slopcop is,
// and pip stashes it by moving it into its temporary directory: a rename,
// which Windows allows for a running program, but across volumes a copy and
// delete, which it does not. Python takes the directory from TMPDIR, TEMP or
// TMP, so all three are set. Without such a directory pip keeps its own.
func pipTempOnVolume(executable string) (env []string, cleanup func()) {
	parent := outsidePackage(executable)
	if parent == "" {
		return nil, func() {}
	}
	// One left by an earlier update, whose stashed launcher was still
	// running when pip cleared up, goes now.
	if stale, err := filepath.Glob(filepath.Join(parent, pipTempPrefix+"*")); err == nil {
		for _, dir := range stale {
			_ = os.RemoveAll(dir)
		}
	}
	dir, err := os.MkdirTemp(parent, pipTempPrefix)
	if err != nil {
		return nil, func() {}
	}
	return []string{"TMPDIR=" + dir, "TEMP=" + dir, "TMP=" + dir}, func() { _ = os.RemoveAll(dir) }
}

// outsidePackage is a directory on the binary's own volume that a package
// manager does not remove while it replaces the package: the one above
// node_modules, or above site-packages.
func outsidePackage(executable string) string {
	if nodeModules, ok := npmNodeModules(executable); ok {
		return filepath.Dir(nodeModules)
	}
	site := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	if strings.EqualFold(filepath.Base(site), "site-packages") {
		return filepath.Dir(site)
	}
	return ""
}

// moveAside moves executable into the first of dirs it can be renamed into,
// where it does not stop a package manager from removing the package's
// directory. A rename fails across volumes, so after the temporary directory
// comes one on the binary's own volume.
func moveAside(executable string, dirs ...string) (string, func(), error) {
	aside := ""
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		// Copies earlier updates moved aside; a process still running one
		// keeps it, and it goes next time.
		if stale, err := filepath.Glob(filepath.Join(dir, asidePrefix+"*")); err == nil {
			for _, file := range stale {
				_ = os.Remove(file)
			}
		}
		placeholder, err := os.CreateTemp(dir, asidePrefix+"*"+filepath.Ext(executable))
		if err != nil {
			continue
		}
		name := placeholder.Name()
		placeholder.Close()
		// Windows will not rename onto an existing file.
		_ = os.Remove(name)
		if os.Rename(executable, name) == nil {
			aside = name
			break
		}
	}
	if aside == "" {
		// Beside itself it would still block the package's removal.
		return "", nil, errors.New("no directory outside the package took it")
	}
	return aside, func() {
		if _, err := os.Lstat(executable); errors.Is(err, fs.ErrNotExist) {
			_ = os.Rename(aside, executable)
		}
	}, nil
}

// CommandLine prints argv as a command to paste into this platform's shell,
// PowerShell on Windows, quoting each argument that shell would split or
// expand.
func CommandLine(argv []string) string { return commandLine(argv, runtime.GOOS) }

// envCommandLine is commandLine with each NAME=value in env set for it:
// before the command in a POSIX shell, by assignments in PowerShell.
func envCommandLine(env, argv []string, goos string) string {
	var line strings.Builder
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		if goos == "windows" {
			fmt.Fprintf(&line, "$env:%s = '%s'; ", name, strings.ReplaceAll(value, "'", "''"))
		} else {
			fmt.Fprintf(&line, "%s=%s ", name, quoteArg(value, goos))
		}
	}
	return line.String() + commandLine(argv, goos)
}

func commandLine(argv []string, goos string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = quoteArg(arg, goos)
	}
	line := strings.Join(quoted, " ")
	if goos == "windows" && len(quoted) > 0 && quoted[0] != argv[0] {
		// PowerShell runs a quoted program only through its call operator.
		line = "& " + line
	}
	return line
}

// quoteArg leaves an argument of plain characters as it is, and otherwise
// single-quotes it: neither a POSIX shell nor PowerShell expands anything in
// single quotes.
func quoteArg(arg, goos string) string {
	plain := arg != "" && strings.IndexFunc(arg, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("%+=:,./_-", r) || r == '@' && goos != "windows" || goos == "windows" && r == '\\')
	}) < 0
	if plain {
		return arg
	}
	if goos == "windows" {
		return "'" + strings.ReplaceAll(arg, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}
