package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// findPackageScript prints the folder the Python imports brokk_slopcop
// from, without running the package's code: the copy pip finds first.
const findPackageScript = `import importlib.util
spec = importlib.util.find_spec("brokk_slopcop")
print(spec.submodule_search_locations[0] if spec and spec.submodule_search_locations else "")`

// PackageUninstall is the command that removes the binary at executable
// through the package manager that installed it, as a program and its
// arguments. A copy that command would not reach, such as a pip --target
// folder or a pipx home other than the configured one, gets an error that
// says how to remove it by hand instead, and so does one that uv added to
// another tool's environment. An npx copy and a binary no package
// manager owns get an error too: there is no package to uninstall.
func PackageUninstall(executable string) ([]string, error) {
	switch ChannelOf(executable) {
	case NPM:
		argv := []string{"npm", "uninstall", "--global"}
		if prefix, ok := npmGlobalPrefix(executable); ok {
			argv = append(argv, "--prefix", prefix)
		}
		return append(argv, "@brokkai/slopcop"), nil
	case NPMProject:
		project := executable
		if nodeModules, ok := npmNodeModules(executable); ok {
			project = filepath.Dir(nodeModules)
		}
		return nil, fmt.Errorf("this slopcop is a dependency of the project in %s. Remove it there: npm uninstall @brokkai/slopcop", project)
	case NPX:
		return nil, errors.New("this slopcop is a copy in npx's cache, which npm clears by itself, so there is no package to uninstall")
	case Pipx:
		if env, ok := hostEnvironment(executable); ok {
			return hostedPipxUninstall(env, pipSitePackages(executable))
		}
		return toolCommand(executable, pipxHome, []string{"pipx", "uninstall", pipxName(executable)}, "Uninstall", "uninstall")
	case UV:
		if env, ok := hostEnvironment(executable); ok {
			return nil, hostedUVUninstall(env, pipSitePackages(executable))
		}
		return toolCommand(executable, uvHome, []string{"uv", "tool", "uninstall", pypiPackage}, "Uninstall", "uninstall")
	case Pip:
		return pipUninstall(executable)
	default:
		return nil, errors.New("no package manager installed " + executable)
	}
}

// pipUninstall is the owning Python's pip uninstall, when that pip finds the
// copy at executable. pip uninstalls the first copy on the Python's path, so
// a copy in a folder pip does not install into gets no command: it is
// removed by deleting the package's folders.
func pipUninstall(executable string) ([]string, error) {
	site := pipSitePackages(executable)
	byHand := fmt.Sprintf("delete %s and the brokk_slopcop-*.dist-info folder beside it", filepath.Join(site, "brokk_slopcop"))
	python, ok := ownerPython(executable)
	if !ok {
		return nil, fmt.Errorf("cannot tell which Python owns %s. Uninstall with that Python: python -m pip uninstall brokk-slopcop, or %s", executable, byHand)
	}
	argv := []string{python, "-m", "pip", "uninstall", "--yes", "brokk-slopcop"}
	scope, _, err := pipScopeOf(python, site)
	if err != nil {
		return nil, fmt.Errorf("cannot ask %s where pip installs (%v), so slopcop does not run pip. Uninstall by hand: %s, or %s", python, err, CommandLine(argv), byHand)
	}
	if scope == pipElsewhere {
		return nil, fmt.Errorf("this slopcop is in %s, where %s -m pip does not install (as with pip install --target, or $PYTHONPATH), so pip would not find it. Remove it by hand: %s", site, python, byHand)
	}
	// pip uninstalls the first copy on the Python's path, which a user site
	// or $PYTHONPATH copy ahead of this one would be.
	found, err := probe([]string{python, "-c", findPackageScript})
	if err != nil || !sameDir(found, filepath.Join(site, "brokk_slopcop")) {
		if err == nil && found != "" {
			err = fmt.Errorf("it finds brokk-slopcop in %s first", found)
		} else if err == nil {
			err = errors.New("it does not find brokk-slopcop")
		}
		return nil, fmt.Errorf("%s -m pip would not uninstall this copy in %s (%v). Remove it by hand: %s", python, site, err, byHand)
	}
	return argv, nil
}

// RemoveBinary deletes the binary at executable, which no package manager
// owns. Windows will not delete a running program, so there it is moved out
// of its folder instead, into the temporary folder or beside itself, and
// aside names where it went: the file to delete once slopcop has exited.
func RemoveBinary(executable string) (aside string, err error) {
	if runtime.GOOS != "windows" {
		if err := os.Remove(executable); err != nil {
			return "", err
		}
		return "", nil
	}
	return moveOut(executable, os.TempDir(), filepath.Dir(executable))
}

// moveOut renames executable into the first of dirs that takes it, under a
// name that marks it as a removed slopcop.
func moveOut(executable string, dirs ...string) (string, error) {
	var last error
	for _, dir := range dirs {
		placeholder, err := os.CreateTemp(dir, asidePrefix+"*"+filepath.Ext(executable))
		if err != nil {
			last = err
			continue
		}
		name := placeholder.Name()
		placeholder.Close()
		// Windows will not rename onto an existing file.
		_ = os.Remove(name)
		if err := os.Rename(executable, name); err != nil {
			last = err
			continue
		}
		return name, nil
	}
	return "", last
}
