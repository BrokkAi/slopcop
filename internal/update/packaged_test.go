package update

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func withLauncherPython(t *testing.T, python string) {
	t.Helper()
	saved := launcherPython
	launcherPython = python
	t.Cleanup(func() { launcherPython = saved })
}

// withProbe has fake answer each query of a package manager or Python.
func withProbe(t *testing.T, fake func(argv []string) (string, error)) {
	t.Helper()
	saved := probe
	probe = fake
	t.Cleanup(func() { probe = saved })
}

// pythonAnswers answers the install-paths query as a Python whose pip
// installs into site and whose user site is user.
func pythonAnswers(site, user string, configured ...string) func([]string) (string, error) {
	return func(argv []string) (string, error) {
		if len(argv) != 3 || argv[1] != "-c" {
			return "", errors.New("unexpected query")
		}
		out, err := json.Marshal(map[string]any{"site": []string{site, site}, "user": user, "configured": configured})
		return string(out), err
	}
}

func TestPackageUpgradeRunsTheChannelsOwnCommand(t *testing.T) {
	withLauncherPython(t, "")
	root := t.TempDir()
	pipxHome := filepath.Join(root, "pipx")
	uvTools := filepath.Join(root, "uv", "tools")
	venv := filepath.Join(root, "venv")
	site := filepath.Join(venv, "lib", "python3.12", "site-packages")
	pipBinary := filepath.Join(site, "brokk_slopcop", "_bin", "slopcop")
	python := filepath.Join(venv, "bin", "python3.12")
	touch(t, python)
	pipxBinary := filepath.Join(pipxHome, "venvs", "brokk-slopcop", "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	uvBinary := filepath.Join(uvTools, "brokk-slopcop", "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	for _, binary := range []string{pipBinary, pipxBinary, uvBinary} {
		touch(t, binary)
	}
	withProbe(t, func(argv []string) (string, error) {
		switch argv[0] {
		case "pipx":
			return pipxHome, nil
		case "uv":
			return uvTools, nil
		}
		return pythonAnswers(site, "")(argv)
	})
	for _, test := range []struct {
		executable string
		want       []string
	}{
		{pipxBinary, []string{"pipx", "upgrade", "brokk-slopcop"}},
		{uvBinary, []string{"uv", "tool", "upgrade", "brokk-slopcop"}},
		{pipBinary, []string{python, "-m", "pip", "install", "--upgrade", "--no-user", "brokk-slopcop==0.0.28"}},
	} {
		got, err := PackageUpgrade(test.executable, "v0.0.28")
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("PackageUpgrade(%q) = %q, %v; want %q", test.executable, got, err, test.want)
		}
	}
}

func TestAToolInstallInAnotherHomeIsNotUpgraded(t *testing.T) {
	root := t.TempDir()
	tail := filepath.Join("brokk-slopcop", "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	pipxHome := filepath.Join(root, "custom", "pipx")
	otherPipx := filepath.Join(root, "home", ".local", "share", "pipx")
	uvTools := filepath.Join(root, "custom", "uv", "tools")
	otherUV := filepath.Join(root, "home", ".local", "share", "uv", "tools")
	pipxBinary := filepath.Join(pipxHome, "venvs", tail)
	uvBinary := filepath.Join(uvTools, tail)
	// A pipx install that is not under venvs/ is no layout pipx makes.
	strayBinary := filepath.Join(root, "pipx", tail)
	for _, file := range []string{pipxBinary, uvBinary, strayBinary} {
		touch(t, file)
	}
	for _, dir := range []string{otherPipx, otherUV} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The same home spelled through a link is the same home.
	linkedPipx := filepath.Join(root, "linked-pipx")
	if err := os.Symlink(pipxHome, linkedPipx); err != nil {
		t.Skip("cannot make a link here:", err)
	}
	pipx := []string{"pipx", "upgrade", "brokk-slopcop"}
	uv := []string{"uv", "tool", "upgrade", "brokk-slopcop"}
	for _, test := range []struct {
		name       string
		executable string
		answer     string // what the tool says its home is; "" fails the query
		envName    string
		envValue   string
		want       []string // nil wants an error naming wantCommand
		wantInErr  string
	}{
		{"pipx home is this one", pipxBinary, pipxHome, "", "", pipx, ""},
		{"pipx home through a link", pipxBinary, linkedPipx, "", "", pipx, ""},
		{"pipx home elsewhere", pipxBinary, otherPipx, "", "", nil, envCommandLine([]string{"PIPX_HOME=" + pipxHome}, pipx, runtime.GOOS)},
		{"old pipx, PIPX_HOME elsewhere", pipxBinary, "", "PIPX_HOME", otherPipx, nil, envCommandLine([]string{"PIPX_HOME=" + pipxHome}, pipx, runtime.GOOS)},
		{"old pipx, PIPX_HOME this one", pipxBinary, "", "PIPX_HOME", pipxHome, pipx, ""},
		{"old pipx, no PIPX_HOME", pipxBinary, "", "", "", pipx, ""},
		{"pipx without venvs", strayBinary, pipxHome, "", "", nil, "cannot tell which pipx home"},
		{"uv tool dir is this one", uvBinary, uvTools, "", "", uv, ""},
		{"uv tool dir elsewhere", uvBinary, otherUV, "", "", nil, envCommandLine([]string{"UV_TOOL_DIR=" + uvTools}, uv, runtime.GOOS)},
		{"old uv, UV_TOOL_DIR elsewhere", uvBinary, "", "UV_TOOL_DIR", otherUV, nil, envCommandLine([]string{"UV_TOOL_DIR=" + uvTools}, uv, runtime.GOOS)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PIPX_HOME", "")
			t.Setenv("UV_TOOL_DIR", "")
			if test.envName != "" {
				t.Setenv(test.envName, test.envValue)
			}
			withProbe(t, func([]string) (string, error) {
				if test.answer == "" {
					return "", errors.New("unknown command")
				}
				return test.answer, nil
			})
			got, err := PackageUpgrade(test.executable, "v0.0.28")
			if test.want != nil {
				if err != nil || !reflect.DeepEqual(got, test.want) {
					t.Fatalf("PackageUpgrade = %q, %v; want %q", got, err, test.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantInErr) {
				t.Fatalf("PackageUpgrade = %q, %v; want an error naming %q", got, err, test.wantInErr)
			}
		})
	}
}

// A custom PIPX_HOME or UV_TOOL_DIR need not have the tool's name in its path:
// the file each tool leaves in its environment tells the install apart.
func TestAToolInstallInACustomDirectoryIsNotTakenForPip(t *testing.T) {
	record := map[string]string{"pipx_metadata.json": pipxMetadataJSON(t, "brokk-slopcop", nil)}
	withLauncherPython(t, "")
	for _, layout := range []struct {
		name string
		tail []string // from the environment to the binary
	}{
		{"unix", []string{"lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop"}},
		{"windows", []string{"Lib", "site-packages", "brokk_slopcop", "_bin", "slopcop.exe"}},
	} {
		for _, test := range []struct {
			name      string
			venvs     string // between the tool's home and the environment
			marker    string
			env       string
			want      Channel
			upgrade   []string
			uninstall []string
		}{
			{"uv", "", "uv-receipt.toml", "UV_TOOL_DIR", UV,
				[]string{"uv", "tool", "upgrade", "brokk-slopcop"}, []string{"uv", "tool", "uninstall", "brokk-slopcop"}},
			{"pipx", "venvs", "pipx_metadata.json", "PIPX_HOME", Pipx,
				[]string{"pipx", "upgrade", "brokk-slopcop"}, []string{"pipx", "uninstall", "brokk-slopcop"}},
		} {
			t.Run(test.name+" "+layout.name, func(t *testing.T) {
				root := t.TempDir()
				home, elsewhere := filepath.Join(root, "opt", "apps"), filepath.Join(root, "elsewhere")
				venv := filepath.Join(home, test.venvs, "brokk-slopcop")
				binary := filepath.Join(append([]string{venv}, layout.tail...)...)
				touch(t, binary)
				if err := os.MkdirAll(elsewhere, 0o755); err != nil {
					t.Fatal(err)
				}
				if got := ChannelOf(binary); got != Pip {
					t.Fatalf("without %s ChannelOf = %v, want Pip", test.marker, got)
				}
				// uv's file need not be read for slopcop's own install; pipx's
				// must name slopcop.
				if err := os.WriteFile(filepath.Join(venv, test.marker), []byte(record[test.marker]), 0o644); err != nil {
					t.Fatal(err)
				}
				if got := ChannelOf(binary); got != test.want {
					t.Fatalf("ChannelOf = %v, want %v", got, test.want)
				}

				withProbe(t, func([]string) (string, error) { return home, nil })
				if got, err := PackageUpgrade(binary, "v0.0.28"); err != nil || !reflect.DeepEqual(got, test.upgrade) {
					t.Errorf("PackageUpgrade = %q, %v; want %q", got, err, test.upgrade)
				}
				if got, err := PackageUninstall(binary); err != nil || !reflect.DeepEqual(got, test.uninstall) {
					t.Errorf("PackageUninstall = %q, %v; want %q", got, err, test.uninstall)
				}

				// With the variable unset again, the tool looks elsewhere, and
				// the command to run by hand sets it.
				withProbe(t, func([]string) (string, error) { return elsewhere, nil })
				want := envCommandLine([]string{test.env + "=" + home}, test.upgrade, runtime.GOOS)
				if got, err := PackageUpgrade(binary, "v0.0.28"); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("PackageUpgrade = %q, %v; want an error naming %q", got, err, want)
				}
			})
		}
	}
}

// globalNpmInstall lays out a global npm install of slopcop as npm does on
// this system, and returns the binary and the prefix.
func globalNpmInstall(t *testing.T) (binary, prefix string) {
	t.Helper()
	prefix = t.TempDir()
	nodeModules := filepath.Join(prefix, "lib", "node_modules")
	shim := filepath.Join(prefix, "bin", "slopcop")
	if runtime.GOOS == "windows" {
		nodeModules = filepath.Join(prefix, "node_modules")
		shim = filepath.Join(prefix, "slopcop.cmd")
	}
	binary = filepath.Join(nodeModules, "@brokkai", "slopcop", "native", "x", "slopcop")
	touch(t, binary)
	touch(t, shim)
	return binary, prefix
}

func TestAGlobalNpmInstallIsUpgradedInItsOwnPrefix(t *testing.T) {
	binary, prefix := globalNpmInstall(t)
	if got := upgradeCommand(binary); got != "npm install --global @brokkai/slopcop@latest" {
		t.Errorf("upgradeCommand = %q", got)
	}
	want := []string{"npm", "install", "--global", "--prefix", prefix, "@brokkai/slopcop@0.0.28"}
	if got, err := PackageUpgrade(binary, "v0.0.28"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("PackageUpgrade = %q, %v; want %q", got, err, want)
	}
}

func TestAnNpmInstallWithoutTheGlobalShimIsNotUpgradedGlobally(t *testing.T) {
	// The global layouts of both systems, but with no shim in the prefix:
	// some other install, such as one made with --prefix and --no-bin-links.
	for _, nodeModules := range []string{filepath.Join("lib", "node_modules"), "node_modules"} {
		binary := filepath.Join(t.TempDir(), nodeModules, "@brokkai", "slopcop", "native", "x", "slopcop")
		touch(t, binary)
		if got, err := PackageUpgrade(binary, "v0.0.28"); err == nil {
			t.Errorf("PackageUpgrade(%q) = %q, want an error", binary, got)
		}
	}
}

func TestAProjectsNpmDependencyIsLeftToTheProject(t *testing.T) {
	project := t.TempDir()
	binary := filepath.Join(project, "node_modules", "@brokkai", "slopcop", "native", "linux_amd64", "slopcop")
	touch(t, binary)
	touch(t, filepath.Join(project, "node_modules", ".bin", "slopcop"))
	if got := ChannelOf(binary); got != NPMProject {
		t.Fatalf("ChannelOf = %v, want NPMProject", got)
	}
	_, err := PackageUpgrade(binary, "v0.0.28")
	if err == nil || !strings.Contains(err.Error(), "npm install @brokkai/slopcop@0.0.28") {
		t.Fatalf("err = %v", err)
	}

	// Installed with --no-bin-links there is no shim, but the project's
	// package.json still gives it away.
	project = t.TempDir()
	binary = filepath.Join(project, "node_modules", "@brokkai", "slopcop", "native", "linux_amd64", "slopcop")
	touch(t, binary)
	touch(t, filepath.Join(project, "package.json"))
	if got := ChannelOf(binary); got != NPMProject {
		t.Fatalf("ChannelOf = %v, want NPMProject", got)
	}
}

func TestPackageUpgradeHasNoCommandWithoutAPackageManager(t *testing.T) {
	for _, executable := range []string{
		"/home/a/.local/bin/slopcop",
		"/home/a/.npm/_npx/0123/node_modules/@brokkai/slopcop/native/linux_amd64/slopcop",
	} {
		if got, err := PackageUpgrade(executable, "v0.0.28"); err == nil {
			t.Errorf("PackageUpgrade(%q) = %q, want an error", executable, got)
		}
	}
}

func TestAPipInstallIsUpgradedByThePythonThatOwnsIt(t *testing.T) {
	withLauncherPython(t, "")
	// A Windows virtual environment keeps its interpreter in Scripts.
	venv := t.TempDir()
	binary := filepath.Join(venv, "Lib", "site-packages", "brokk_slopcop", "_bin", "slopcop.exe")
	python := filepath.Join(venv, "Scripts", "python.exe")
	touch(t, python)
	if got, ok := ownerPython(binary); !ok || got != python {
		t.Fatalf("ownerPython = %q, %v; want %q", got, ok, python)
	}

	// The interpreter the launcher names wins over any found on disk.
	launcher := filepath.Join(t.TempDir(), "python3")
	touch(t, launcher)
	withLauncherPython(t, launcher)
	if got, ok := ownerPython(binary); !ok || got != launcher {
		t.Fatalf("ownerPython = %q, %v; want the launcher's %q", got, ok, launcher)
	}
}

func TestAPipInstallIsUpgradedOnlyWherePipInstalls(t *testing.T) {
	root := t.TempDir()
	python := filepath.Join(root, "python3")
	touch(t, python)
	withLauncherPython(t, python)
	sitePackages := filepath.Join(root, "prefix", "lib", "python3.12", "site-packages")
	userSite := filepath.Join(root, "home", ".local", "lib", "python3.12", "site-packages")
	otherUser := filepath.Join(root, "userbase", "lib", "python3.12", "site-packages")
	target := filepath.Join(root, "tools")
	for _, dir := range []string{sitePackages, userSite, otherUser, target} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	upgrade := []string{python, "-m", "pip", "install", "--upgrade", "--no-user", "brokk-slopcop==0.0.28"}
	user := []string{python, "-m", "pip", "install", "--upgrade", "--user", "brokk-slopcop==0.0.28"}
	inPlace := func(site string) string {
		return CommandLine([]string{python, "-m", "pip", "install", "--upgrade", "--no-user", "--target", site, "brokk-slopcop==0.0.28"})
	}
	for _, test := range []struct {
		name      string
		site      string   // holds brokk_slopcop
		pipSite   string   // where the Python's pip installs; "" fails the query
		pipUser   string   // its user site; "" when off
		settings  []string // pip settings that choose where it installs
		want      []string
		wantInErr string
	}{
		{"its own site-packages", sitePackages, sitePackages, userSite, nil, upgrade, ""},
		{"the user site", userSite, sitePackages, userSite, nil, user, ""},
		// pip install --target tools, run through PYTHONPATH.
		{"a --target folder", target, sitePackages, userSite, nil, nil, inPlace(target)},
		// A user site run through PYTHONPATH while PYTHONUSERBASE names another.
		{"a user site PYTHONUSERBASE does not name", userSite, sitePackages, otherUser, nil, nil, inPlace(userSite)},
		// In a virtual environment the user site is off.
		{"a user site with the user site off", userSite, sitePackages, "", nil, nil, inPlace(userSite)},
		{"a Python that cannot say", sitePackages, "", "", nil, nil, "cannot ask " + python},
		// $PIP_TARGET or a pip.conf prefix sends the install elsewhere.
		{"PIP_TARGET set", sitePackages, sitePackages, userSite, []string{"PIP_TARGET"}, nil, "settings (PIP_TARGET)"},
		{"PIP_PREFIX set", sitePackages, sitePackages, userSite, []string{"PIP_PREFIX"}, nil, "Clear them, then upgrade"},
		{"a pip.conf prefix", sitePackages, sitePackages, userSite, []string{"install.prefix"}, nil, inPlace(sitePackages)},
	} {
		t.Run(test.name, func(t *testing.T) {
			withProbe(t, func(argv []string) (string, error) {
				if test.pipSite == "" {
					return "", errors.New("exit status 1")
				}
				return pythonAnswers(test.pipSite, test.pipUser, test.settings...)(argv)
			})
			binary := filepath.Join(test.site, "brokk_slopcop", "_bin", "slopcop")
			got, err := PackageUpgrade(binary, "v0.0.28")
			if test.want != nil {
				if err != nil || !reflect.DeepEqual(got, test.want) {
					t.Fatalf("PackageUpgrade = %q, %v; want %q", got, err, test.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantInErr) {
				t.Fatalf("PackageUpgrade = %q, %v; want an error naming %q", got, err, test.wantInErr)
			}
		})
	}
}

func TestPipIsGivenATemporaryFolderOnTheBinarysVolume(t *testing.T) {
	prefix := t.TempDir()
	binary := filepath.Join(prefix, "Lib", "site-packages", "brokk_slopcop", "_bin", "slopcop.exe")
	touch(t, binary)
	lib := filepath.Join(prefix, "Lib")
	// One an earlier update left behind goes.
	stale := filepath.Join(lib, pipTempPrefix+"old")
	touch(t, filepath.Join(stale, "slopcop.exe"))
	env, cleanup := pipTempOnVolume(binary)
	if len(env) != 3 {
		t.Fatalf("env = %q", env)
	}
	dir := strings.TrimPrefix(env[0], "TMPDIR=")
	if want := []string{"TMPDIR=" + dir, "TEMP=" + dir, "TMP=" + dir}; !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %q, want %q", env, want)
	}
	if filepath.Dir(dir) != lib {
		t.Fatalf("temporary folder %s is not beside the package in %s", dir, lib)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("temporary folder: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale folder: %v", err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("temporary folder after cleanup: %v", err)
	}

	// With no folder outside the package, pip keeps its own.
	if env, _ := pipTempOnVolume("slopcop.exe"); env != nil {
		t.Fatalf("env = %q", env)
	}
}

func TestMissingFromNamesTheRegistryOnlyWhenItLacksTheRelease(t *testing.T) {
	prefix := t.TempDir()
	npm := filepath.Join(prefix, "lib", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	shim := filepath.Join(prefix, "bin", "slopcop")
	if runtime.GOOS == "windows" {
		npm = filepath.Join(prefix, "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
		shim = filepath.Join(prefix, "slopcop.cmd")
	}
	touch(t, npm)
	touch(t, shim)
	const pip = "/venv/lib/python3.12/site-packages/brokk_slopcop/_bin/slopcop"
	const injected = "/home/a/.local/share/pipx/venvs/tox/lib/python3.12/site-packages/brokk_slopcop/_bin/slopcop"
	cases := []struct {
		name, executable, stderr, want string
	}{
		{"npm lacks it", npm, "npm error code ETARGET\nnpm error notarget No matching version found for @brokkai/slopcop@0.0.47.\n", "npm"},
		{"npm hides a version that is too new", npm, "npm error code ETARGET\nnpm error notarget No matching version found for @brokkai/slopcop@0.0.47 with a date before 12/1/2026.\n", ""},
		{"npm lacks permission", npm, "npm error code EACCES\n", ""},
		{"PyPI lacks it", pip, "ERROR: Could not find a version that satisfies the requirement brokk-slopcop==0.0.47 (from versions: 0.0.45, 0.0.46)\nERROR: No matching distribution found for brokk-slopcop==0.0.47\n", "PyPI"},
		{"uv lacks it", injected, "  × No solution found when resolving dependencies:\n  ╰─▶ Because there is no version of brokk-slopcop==0.0.47 and you require\n      brokk-slopcop==0.0.47, we can conclude that your requirements are\n", "PyPI"},
		{"pipx with pip lacks it", injected, "    ERROR: Could not find a version that satisfies the requirement brokk-slopcop==0.0.47 (from versions: 0.0.45, 0.0.46)\n    ERROR: No matching distribution found for\n    brokk-slopcop==0.0.47\n", "PyPI"},
		{"pipx fails otherwise", injected, "Fatal error from uv prevented installation.\n", ""},
		{"pip is offline", pip, "ERROR: Could not find a version that satisfies the requirement brokk-slopcop==0.0.47 (from versions: none)\nERROR: No matching distribution found for brokk-slopcop==0.0.47\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MissingFrom(tc.executable, "v0.0.47", tc.stderr); got != tc.want {
				t.Fatalf("MissingFrom = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEnvCommandLineSetsEachVariableForTheShell(t *testing.T) {
	argv := []string{"pipx", "upgrade", "brokk-slopcop"}
	for _, test := range []struct {
		goos string
		env  []string
		want string
	}{
		{"linux", []string{"PIPX_HOME=/opt/pipx"}, "PIPX_HOME=/opt/pipx pipx upgrade brokk-slopcop"},
		{"darwin", []string{"PIPX_HOME=/Users/a/my pipx"}, "PIPX_HOME='/Users/a/my pipx' pipx upgrade brokk-slopcop"},
		{"windows", []string{`PIPX_HOME=C:\Users\it's\pipx`}, `$env:PIPX_HOME = 'C:\Users\it''s\pipx'; pipx upgrade brokk-slopcop`},
	} {
		if got := envCommandLine(test.env, argv, test.goos); got != test.want {
			t.Errorf("envCommandLine(%q, %s) = %s, want %s", test.env, test.goos, got, test.want)
		}
	}
}

func TestAPipInstallWhosePythonCannotBeFoundSaysSo(t *testing.T) {
	// A user-site install has no interpreter beside its site-packages, and a
	// launcher that names a missing file is not believed.
	withLauncherPython(t, filepath.Join(t.TempDir(), "gone"))
	binary := filepath.Join(t.TempDir(), "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	_, err := PackageUpgrade(binary, "v0.0.28")
	if err == nil || !strings.Contains(err.Error(), "python -m pip install --upgrade brokk-slopcop==0.0.28") {
		t.Fatalf("err = %v", err)
	}
}

func TestCommandLineQuotesWhatAShellWouldSplitOrExpand(t *testing.T) {
	for _, test := range []struct {
		goos string
		argv []string
		want string
	}{
		// PowerShell: single quotes expand nothing, and a quoted program
		// runs through the call operator.
		{"windows", []string{`C:\Program Files\Python\python.exe`, "-m", "pip"}, `& 'C:\Program Files\Python\python.exe' -m pip`},
		{"windows", []string{`C:\Python312\python.exe`, "brokk-slopcop==0.0.28"}, `C:\Python312\python.exe brokk-slopcop==0.0.28`},
		{"windows", []string{"npm", "--prefix", `C:\Users\it's $me`, "@brokkai/slopcop@0.0.28"}, `npm --prefix 'C:\Users\it''s $me' '@brokkai/slopcop@0.0.28'`},
		// Inside single quotes a POSIX shell expands neither $ nor `.
		{"linux", []string{"npm", "--prefix", "/home/a/$TOOLS/`x`", "@brokkai/slopcop@0.0.28"}, "npm --prefix '/home/a/$TOOLS/`x`' @brokkai/slopcop@0.0.28"},
		{"darwin", []string{"/Users/a/it's here/python3"}, `'/Users/a/it'\''s here/python3'`},
	} {
		if got := commandLine(test.argv, test.goos); got != test.want {
			t.Errorf("commandLine(%q, %s) = %s, want %s", test.argv, test.goos, got, test.want)
		}
	}
}

func TestARunningBinaryIsMovedOutOfThePackageAndRestoredOnFailure(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "_bin", "slopcop.exe")
	touch(t, executable)
	aside := t.TempDir()
	_, restore, err := moveAside(executable, aside)
	if err != nil {
		t.Fatal(err)
	}
	if isFile(executable) {
		t.Fatal("the binary is still in the package")
	}
	if moved, _ := filepath.Glob(filepath.Join(aside, asidePrefix+"*.exe")); len(moved) != 1 {
		t.Fatalf("moved aside: %q", moved)
	}
	// The upgrade failed and left nothing there: the old binary returns.
	restore()
	if !isFile(executable) {
		t.Fatal("the binary was not put back")
	}

	// An upgrade that wrote a new binary keeps it, and the next update
	// clears the copy moved aside.
	_, restore, err = moveAside(executable, aside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore()
	if data, _ := os.ReadFile(executable); string(data) != "new" {
		t.Fatalf("binary = %q, want the upgrade's", data)
	}
	if _, _, err := moveAside(executable, aside); err != nil {
		t.Fatal(err)
	}
	if moved, _ := filepath.Glob(filepath.Join(aside, asidePrefix+"*")); len(moved) != 1 {
		t.Fatalf("moved aside: %q, want only the latest", moved)
	}

	// A directory it cannot be moved into, as across volumes, is passed
	// over for the next one.
	touch(t, executable)
	next := t.TempDir()
	if _, _, err := moveAside(executable, filepath.Join(aside, "missing"), next); err != nil {
		t.Fatal(err)
	}
	if moved, _ := filepath.Glob(filepath.Join(next, asidePrefix+"*")); len(moved) != 1 {
		t.Fatalf("moved aside: %q", moved)
	}

	// With nowhere outside the package to go, it stays, and says so.
	touch(t, executable)
	if _, _, err := moveAside(executable, filepath.Join(aside, "missing")); err == nil {
		t.Fatal("moveAside with nowhere to go succeeded")
	}
	if !isFile(executable) {
		t.Fatal("the binary moved")
	}
}

func TestTheFolderOutsideThePackageIsAboveIt(t *testing.T) {
	npm := filepath.Join("p", "lib", "node_modules", "@brokkai", "slopcop", "native", "linux_amd64", "slopcop")
	pip := filepath.Join("v", "Lib", "site-packages", "brokk_slopcop", "_bin", "slopcop.exe")
	for executable, want := range map[string]string{npm: filepath.Join("p", "lib"), pip: filepath.Join("v", "Lib"), "slopcop": ""} {
		if got := outsidePackage(executable); got != want {
			t.Errorf("outsidePackage(%q) = %q, want %q", executable, got, want)
		}
	}
}
