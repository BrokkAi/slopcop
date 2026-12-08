package update

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestPackageUninstallRunsTheChannelsOwnCommand(t *testing.T) {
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
	npmBinary, prefix := globalNpmInstall(t)
	withProbe(t, func(argv []string) (string, error) {
		switch argv[0] {
		case "pipx":
			return pipxHome, nil
		case "uv":
			return uvTools, nil
		}
		if argv[len(argv)-1] == findPackageScript {
			return filepath.Join(site, "brokk_slopcop"), nil
		}
		// pip's install settings do not change what it uninstalls.
		return pythonAnswers(site, "", "PIP_TARGET")(argv)
	})
	for _, test := range []struct {
		executable string
		want       []string
	}{
		{npmBinary, []string{"npm", "uninstall", "--global", "--prefix", prefix, "@brokkai/slopcop"}},
		{pipxBinary, []string{"pipx", "uninstall", "brokk-slopcop"}},
		{uvBinary, []string{"uv", "tool", "uninstall", "brokk-slopcop"}},
		{pipBinary, []string{python, "-m", "pip", "uninstall", "--yes", "brokk-slopcop"}},
	} {
		got, err := PackageUninstall(test.executable)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("PackageUninstall(%q) = %q, %v; want %q", test.executable, got, err, test.want)
		}
	}
}

func TestPackageUninstallRefusesACopyItsCommandWouldNotReach(t *testing.T) {
	withLauncherPython(t, "")
	root := t.TempDir()
	// A pip --target copy: the Python's pip installs elsewhere.
	target := filepath.Join(root, "target", "lib", "python3.12", "site-packages")
	pipBinary := filepath.Join(target, "brokk_slopcop", "_bin", "slopcop")
	touch(t, pipBinary)
	touch(t, filepath.Join(root, "target", "bin", "python3"))
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	// A pipx home other than the one pipx uses here.
	pipxBinary := filepath.Join(root, "old", "pipx", "venvs", "brokk-slopcop", "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	touch(t, pipxBinary)
	withProbe(t, func(argv []string) (string, error) {
		if argv[0] == "pipx" {
			return elsewhere, nil
		}
		return pythonAnswers(elsewhere, "")(argv)
	})
	project := filepath.Join(root, "app", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	touch(t, project)
	touch(t, filepath.Join(root, "app", "package.json"))
	npx := filepath.Join(root, "_npx", "1", "node_modules", "@brokkai", "slopcop", "native", "x", "slopcop")
	touch(t, npx)
	for _, test := range []struct {
		executable, says string
	}{
		{pipBinary, "delete"},
		{pipxBinary, "PIPX_HOME="},
		{project, "npm uninstall @brokkai/slopcop"},
		{npx, "npx"},
		{filepath.Join(root, "bin", "slopcop"), "no package manager"},
	} {
		if runtime.GOOS == "windows" && test.says == "PIPX_HOME=" {
			test.says = "$env:PIPX_HOME"
		}
		got, err := PackageUninstall(test.executable)
		if err == nil || !strings.Contains(err.Error(), test.says) {
			t.Errorf("PackageUninstall(%q) = %q, %v; want an error saying %q", test.executable, got, err, test.says)
		}
	}
}

func TestRemoveBinaryTakesTheFileAway(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "slopcop")
	touch(t, binary)
	aside, err := RemoveBinary(binary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(binary); !os.IsNotExist(err) {
		t.Errorf("%s is still there", binary)
	}
	if aside != "" {
		_ = os.Remove(aside)
	}
}

func TestPipUninstallRefusesACopyAnotherCopyShadows(t *testing.T) {
	withLauncherPython(t, "")
	root := t.TempDir()
	site := filepath.Join(root, "lib", "python3.12", "site-packages")
	user := filepath.Join(root, "user", "site-packages")
	binary := filepath.Join(site, "brokk_slopcop", "_bin", "slopcop")
	touch(t, binary)
	touch(t, filepath.Join(user, "brokk_slopcop", "_bin", "slopcop"))
	touch(t, filepath.Join(root, "bin", "python3.12"))
	// The user site, or $PYTHONPATH, puts another copy first.
	withProbe(t, func(argv []string) (string, error) {
		if argv[len(argv)-1] == findPackageScript {
			return filepath.Join(user, "brokk_slopcop"), nil
		}
		return pythonAnswers(site, user)(argv)
	})
	if got, err := PackageUninstall(binary); err == nil || !strings.Contains(err.Error(), filepath.Join(user, "brokk_slopcop")) {
		t.Errorf("PackageUninstall = %q, %v; want an error naming the copy pip finds first", got, err)
	}
}
