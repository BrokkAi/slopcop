package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	// pypiPackage is slopcop's name on PyPI.
	pypiPackage = "brokk-slopcop"
	// pipxMetadata and uvReceiptFile are the files pipx and uv leave at the
	// root of each environment they make.
	pipxMetadata  = "pipx_metadata.json"
	uvReceiptFile = "uv-receipt.toml"
)

// nameSeparators are the runs of characters Python package names may spell
// differently: Brokk_Slopcop is brokk-slopcop.
var nameSeparators = regexp.MustCompile(`[-_.]+`)

func isPyPIPackage(name string) bool {
	return nameSeparators.ReplaceAllString(strings.ToLower(name), "-") == pypiPackage
}

// hostEnvironment is the pipx or uv environment of another tool that the
// binary at executable was added to, as by pipx inject or uv tool install
// --with: one with pipx's or uv's file at its root that slopcop does not own.
// Its folder is the name pipx or uv knows the tool by. The commands for
// slopcop's own install do not reach such a copy.
func hostEnvironment(executable string) (string, bool) {
	env, ok := pythonEnvironment(executable)
	if !ok || ownsEnvironment(env) {
		return "", false
	}
	return env, isFile(filepath.Join(env, uvReceiptFile)) || isFile(filepath.Join(env, pipxMetadata))
}

// ownsEnvironment reports whether env was made for slopcop itself. pipx's
// record says so where there is one, since a pipx install --suffix can give
// slopcop's environment another name, or another tool's slopcop's name. A
// record that cannot be read, or names no package, does not make it
// slopcop's: pipx uninstall would remove whatever tool is there.
func ownsEnvironment(env string) bool {
	record, err := readPipxRecord(env)
	if errors.Is(err, fs.ErrNotExist) {
		return strings.EqualFold(filepath.Base(env), pypiPackage)
	}
	return err == nil && isPyPIPackage(record.Main.Package)
}

// requiresSlopcop finds the dependency on slopcop in a package's METADATA.
var requiresSlopcop = regexp.MustCompile(`(?im)^Requires-Dist:\s*brokk[-_.]+slopcop\s*($|[^\s\w.-])`)

// checkDependents is an error when a package in site, which holds another
// tool's packages, depends on slopcop: another version could break it, and
// so would none. does says what is not done, and tool whose environment it is.
func checkDependents(site, tool, does string) error {
	// Listed, not globbed: the path may hold characters a pattern reads.
	entries, err := os.ReadDir(site)
	if err != nil {
		return fmt.Errorf("cannot tell whether a package of %s depends on slopcop: %w", tool, err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".dist-info") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(site, entry.Name(), "METADATA"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot tell whether a package of %s depends on slopcop: %w", tool, err)
		}
		// The description follows the first empty line.
		headers, _, _ := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n")
		if requiresSlopcop.MatchString(headers) {
			name, _, _ := strings.Cut(entry.Name(), "-")
			return fmt.Errorf("this slopcop is in the environment of %s, where %s depends on it, so slopcop does not %s it. It changes with %s", tool, name, does, tool)
		}
	}
	return nil
}

// pipxRecord is what pipx_metadata.json says of an environment.
type pipxRecord struct {
	Main struct {
		Package string `json:"package"`
	} `json:"main_package"`
	Injected map[string]pipxInjection `json:"injected_packages"`
}

// pipxInjection is a package added to an environment by pipx inject.
type pipxInjection struct {
	Source      string `json:"package_or_url"`
	IncludeApps bool   `json:"include_apps"`
	Suffix      string `json:"suffix"`
	Pinned      bool   `json:"pinned"`
	// The rest is lost when the package is injected again without the same
	// options.
	PipArgs       any `json:"pip_args"`
	Cooldown      any `json:"cooldown_days"`
	LockFile      any `json:"lock_file"`
	Dependencies  any `json:"include_dependencies"`
	ResourcesFrom any `json:"include_resources_from"`
	Preinstall    any `json:"preinstall_packages"`
}

// releaseSource is a pipx source that a pinned release may stand in for:
// the package by name, or a release of it.
var releaseSource = regexp.MustCompile(`(?i)^brokk[-_.]+slopcop(==[0-9][0-9a-z.]*)?$`)

// settings names what injecting the package again would lose.
func (p pipxInjection) settings() []string {
	var names []string
	for _, setting := range []struct {
		name  string
		value any
	}{
		{"pip_args", p.PipArgs}, {"cooldown_days", p.Cooldown}, {"lock_file", p.LockFile},
		{"include_dependencies", p.Dependencies}, {"include_resources_from", p.ResourcesFrom},
		{"preinstall_packages", p.Preinstall},
	} {
		list, isList := setting.value.([]any)
		if setting.value != nil && setting.value != false && setting.value != "" && !(isList && len(list) == 0) {
			names = append(names, setting.name)
		}
	}
	if !releaseSource.MatchString(p.Source) {
		names = append(names, "package_or_url")
	}
	return names
}

func readPipxRecord(env string) (pipxRecord, error) {
	var record pipxRecord
	data, err := os.ReadFile(filepath.Join(env, pipxMetadata))
	if err != nil {
		return record, err
	}
	return record, json.Unmarshal(data, &record)
}

// injection is pipx's record of slopcop in another tool's environment, and
// whether it has one.
func (r pipxRecord) injection() (pipxInjection, bool) {
	for name, found := range r.Injected {
		if isPyPIPackage(name) {
			return found, true
		}
	}
	return pipxInjection{}, false
}

// hostedPipxUpgrade is the pipx command that installs release over the copy
// in env, another tool's environment. pipx upgrade --include-injected would
// upgrade that tool too, so slopcop alone is injected again. A copy pipx did
// not inject, pins, or holds with settings that would be lost gets an error
// that names the command.
func hostedPipxUpgrade(env, site, release string) ([]string, error) {
	tool, spec := filepath.Base(env), pypiPackage+"=="+release
	if err := checkDependents(site, tool, "upgrade"); err != nil {
		return nil, err
	}
	record, err := readPipxRecord(env)
	if err != nil {
		return nil, fmt.Errorf("cannot read what pipx installed in %s: %w", env, err)
	}
	injected, ok := record.injection()
	if !ok {
		return nil, fmt.Errorf("this slopcop is in pipx's environment for %s, but pipx did not inject it there: %s may depend on it, and need the version it has. To upgrade it anyway: %s",
			tool, tool, pipxHome.byHand(env, []string{"pipx", "runpip", tool, "install", "--upgrade", spec}))
	}
	argv := []string{"pipx", "inject", "--force"}
	if injected.IncludeApps {
		// Without it pipx would take slopcop off the PATH.
		argv = append(argv, "--include-apps")
	}
	if injected.Suffix != "" {
		argv = append(argv, "--with-suffix")
	}
	argv = append(argv, tool, spec)
	if injected.Pinned {
		return nil, fmt.Errorf("pipx pins this slopcop in its environment for %s, so slopcop does not upgrade it. To upgrade it anyway: %s", tool, pipxHome.byHand(env, argv))
	}
	if settings := injected.settings(); len(settings) > 0 {
		return nil, fmt.Errorf("this slopcop was injected into pipx's environment for %s with settings of its own (%s in %s), which injecting it again would drop. Upgrade it by hand, with the same options added: %s",
			tool, strings.Join(settings, ", "), filepath.Join(env, pipxMetadata), pipxHome.byHand(env, argv))
	}
	return pipxHome.command(env, argv, "Upgrade", "upgrade")
}

// hostedPipxUninstall is the pipx command that removes the copy in env,
// another tool's environment, and leaves that tool.
func hostedPipxUninstall(env, site string) ([]string, error) {
	tool := filepath.Base(env)
	if err := checkDependents(site, tool, "uninstall"); err != nil {
		return nil, err
	}
	record, err := readPipxRecord(env)
	if err != nil {
		return nil, fmt.Errorf("cannot read what pipx installed in %s: %w", env, err)
	}
	if _, ok := record.injection(); !ok {
		return nil, fmt.Errorf("this slopcop is in pipx's environment for %s, but pipx did not inject it there: %s may depend on it. If it does not, remove it: %s",
			tool, tool, pipxHome.byHand(env, []string{"pipx", "runpip", tool, "uninstall", pypiPackage}))
	}
	return pipxHome.command(env, []string{"pipx", "uninject", tool, pypiPackage}, "Uninstall", "uninstall")
}

// uvReceipt is what uv-receipt.toml says of an environment.
type uvReceipt struct {
	Requirements []map[string]any `toml:"requirements"`
	Python       string           `toml:"python"`
	Entrypoints  []struct {
		InstallPath string `toml:"install-path"`
		From        string `toml:"from"`
	} `toml:"entrypoints"`
	Options map[string]any `toml:"options"`
	// settings names what else uv resolves the environment with: its
	// options, and keys this slopcop does not know.
	settings []string
}

func readUVReceipt(env string) (uvReceipt, error) {
	var file struct {
		Tool uvReceipt `toml:"tool"`
	}
	meta, err := toml.DecodeFile(filepath.Join(env, uvReceiptFile), &file)
	if err != nil {
		return uvReceipt{}, err
	}
	receipt := file.Tool
	for name := range receipt.Options {
		receipt.settings = append(receipt.settings, name)
	}
	for _, key := range meta.Undecoded() {
		// [tool] <name>, however deep the unknown key is; what an entry point
		// says beyond the fields read here changes nothing.
		if len(key) > 1 && key[0] == "tool" && key[1] != "entrypoints" {
			receipt.settings = append(receipt.settings, key[1])
		}
	}
	slices.Sort(receipt.settings)
	receipt.settings = slices.Compact(receipt.settings)
	return receipt, nil
}

// slopcop reports whether uv was asked for slopcop in the environment, and
// whether it was asked for more than the name, such as a version.
func (r uvReceipt) slopcop() (listed, constrained bool) {
	for _, requirement := range r.Requirements {
		if name, _ := requirement["name"].(string); isPyPIPackage(name) {
			listed = true
			constrained = constrained || len(requirement) > 1
		}
	}
	return listed, constrained
}

// reinstall is the uv tool install command that gives env the same tool with
// slopcop as spec names it, or without slopcop when spec is "". ok is false
// when the receipt holds something the command cannot repeat for certain.
func (r uvReceipt) reinstall(env, spec string) (command string, ok bool) {
	tool := filepath.Base(env)
	if len(r.settings) > 0 || len(r.Requirements) == 0 {
		return "", false
	}
	argv := []string{"uv", "tool", "install"}
	if r.Python != "" {
		argv = append(argv, "--python", r.Python)
	}
	seen := map[string]bool{}
	for i, requirement := range r.Requirements {
		name, _ := requirement["name"].(string)
		text, plain := requirementText(requirement)
		switch {
		case i == 0:
			// uv lists the tool itself first.
			if !plain || !strings.EqualFold(name, tool) {
				return "", false
			}
			argv = append(argv, text)
		case isPyPIPackage(name):
			continue
		case !plain:
			return "", false
		case !seen[text]:
			argv = append(argv, "--with", text)
		}
		seen[text] = true
	}
	if spec != "" {
		argv = append(argv, "--with", spec)
	}
	binDir := ""
	for _, entry := range r.Entrypoints {
		if binDir == "" && entry.InstallPath != "" {
			binDir = filepath.Dir(entry.InstallPath)
		}
		if entry.From == "" || strings.EqualFold(entry.From, tool) || seen["from "+entry.From] || spec == "" && isPyPIPackage(entry.From) {
			continue
		}
		seen["from "+entry.From] = true
		argv = append(argv, "--with-executables-from", entry.From)
	}
	// uv moves a tool's executables to the folder it uses now, so the one
	// they are in is named when it is another.
	var vars []string
	if home := filepath.Dir(env); uvHome.usesAnother(home) != "" {
		vars = append(vars, uvHome.env+"="+home)
	}
	if binDir != "" {
		if used, err := probe([]string{"uv", "tool", "dir", "--bin"}); err != nil || !sameDir(used, binDir) {
			vars = append(vars, "UV_TOOL_BIN_DIR="+binDir)
		}
	}
	return envCommandLine(vars, argv, runtime.GOOS), true
}

// requirementText is a requirement of uv's receipt as uv's command line
// takes it, when it is no more than a name, extras and versions.
func requirementText(requirement map[string]any) (string, bool) {
	text, ok := requirement["name"].(string)
	for key := range requirement {
		ok = ok && (key == "name" || key == "extras" || key == "specifier")
	}
	if extras, listed := requirement["extras"].([]any); listed && len(extras) > 0 {
		names := make([]string, len(extras))
		for i, extra := range extras {
			names[i] = fmt.Sprint(extra)
		}
		text += "[" + strings.Join(names, ",") + "]"
	}
	if specifier, given := requirement["specifier"].(string); given {
		text += specifier
	}
	return text, ok
}

// uvPip is a uv pip command on env alone. env is also the folder it runs in,
// since a project's own uv settings could send an install elsewhere.
func uvPip(env, verb string, args ...string) []string {
	return append([]string{"uv", "pip", verb, "--directory", env, "--python", env}, args...)
}

// hostedUVUpgrade is the uv command that installs release over the copy in
// env, another tool's environment. uv tool upgrade would upgrade that tool
// too, so uv pip installs slopcop alone. When uv's own record would undo
// that, or uv pip would not install as uv tool does or where this copy is,
// the error names the command instead.
func hostedUVUpgrade(env, site, release string) ([]string, error) {
	tool, spec := filepath.Base(env), pypiPackage+"=="+release
	if err := checkDependents(site, tool, "upgrade"); err != nil {
		return nil, err
	}
	argv := uvPip(env, "install", spec)
	receipt, err := readUVReceipt(env)
	if err != nil {
		return nil, fmt.Errorf("cannot read what uv installed in %s (%w). Upgrade the slopcop there by hand: %s", env, err, CommandLine(argv))
	}
	listed, constrained := receipt.slopcop()
	switch {
	case !listed:
		return nil, fmt.Errorf("this slopcop is in uv's environment for %s, but uv was not asked for it there: %s may depend on it, and need the version it has. To upgrade it anyway: %s", tool, tool, CommandLine(argv))
	case constrained:
		// The next uv tool upgrade of the tool would put the old one back.
		command, ok := receipt.reinstall(env, spec)
		if !ok {
			return nil, fmt.Errorf("this slopcop was added to uv's environment for %s with a version or source of its own, which uv would return to. Run the uv tool install command that installed %s again, with --with %s", tool, tool, spec)
		}
		return nil, fmt.Errorf("this slopcop was added to uv's environment for %s with a version or source of its own, which uv would return to. Install %s again with the new one: %s", tool, tool, command)
	case len(receipt.settings) > 0:
		return nil, fmt.Errorf("uv installed %s with settings (%s in %s) that uv pip does not read, so slopcop does not run it. Upgrade the slopcop there by hand, with the same options added: %s",
			tool, strings.Join(receipt.settings, ", "), filepath.Join(env, uvReceiptFile), CommandLine(argv))
	}
	shown, err := probe(uvPip(env, "show", pypiPackage))
	// uv pip show exits 1 for a package it does not find.
	var failed *exec.ExitError
	if err == nil && !uvShows(shown, site) || errors.As(err, &failed) {
		err = errors.New("it does not find this copy, as when uv's settings name a target or prefix")
	}
	if err != nil {
		return nil, fmt.Errorf("cannot tell that uv pip would upgrade the slopcop in %s (%w), so slopcop does not run it. Upgrade it by hand: %s", env, err, CommandLine(uvPip(env, "install", "--no-config", spec)))
	}
	return argv, nil
}

// uvShows reports whether uv pip show found the package in site.
func uvShows(shown, site string) bool {
	for _, line := range strings.Split(shown, "\n") {
		if location, ok := strings.CutPrefix(strings.TrimSpace(line), "Location:"); ok {
			return sameDir(strings.TrimSpace(location), site)
		}
	}
	return false
}

// hostedUVUninstall names what removes the copy in env, another tool's
// environment. It is always an error: uv removes a package added to a tool
// only as it installs that tool again without it, and slopcop does not touch
// another tool.
func hostedUVUninstall(env, site string) error {
	tool := filepath.Base(env)
	if err := checkDependents(site, tool, "uninstall"); err != nil {
		return err
	}
	receipt, err := readUVReceipt(env)
	if err != nil {
		return fmt.Errorf("cannot read what uv installed in %s: %w", env, err)
	}
	if listed, _ := receipt.slopcop(); !listed {
		return fmt.Errorf("this slopcop is in uv's environment for %s, but uv was not asked for it there: %s may depend on it. If it does not, remove it: %s", tool, tool, CommandLine(uvPip(env, "uninstall", pypiPackage)))
	}
	command, ok := receipt.reinstall(env, "")
	if !ok {
		return fmt.Errorf("this slopcop was added to uv's environment for %s, and uv removes it only by installing %s again. Run the uv tool install command that installed %s, without %s", tool, tool, tool, pypiPackage)
	}
	return fmt.Errorf("this slopcop was added to uv's environment for %s, and uv removes it only by installing %s again without it: %s", tool, tool, command)
}
