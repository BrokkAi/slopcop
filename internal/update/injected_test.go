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

// hostedBinary makes the environment env as another tool's, with slopcop
// added to it and record as the file named marker at its root.
func hostedBinary(t *testing.T, env, marker, record string) string {
	t.Helper()
	binary := filepath.Join(env, "lib", "python3.12", "site-packages", "brokk_slopcop", "_bin", "slopcop")
	touch(t, binary)
	if err := os.WriteFile(filepath.Join(env, marker), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	return binary
}

// pipxMetadataJSON is the part of pipx_metadata.json read here, for an
// environment of main that slopcop was injected into with changes to what
// pipx records by default. Nil changes inject nothing.
func pipxMetadataJSON(t *testing.T, main string, changes map[string]any) string {
	t.Helper()
	injected := map[string]any{}
	if changes != nil {
		slopcop := map[string]any{
			"package": "brokk-slopcop", "package_or_url": "brokk-slopcop", "include_apps": true,
			"suffix": "", "pinned": false, "pip_args": []string{}, "cooldown_days": nil, "lock_file": nil,
			"include_dependencies": false, "include_resources_from": []string{}, "preinstall_packages": []string{},
		}
		for key, value := range changes {
			slopcop[key] = value
		}
		injected["brokk-slopcop"] = slopcop
	}
	data, err := json.Marshal(map[string]any{"main_package": map[string]any{"package": main}, "injected_packages": injected})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// checkCommand checks a package command against want, or, when want is nil,
// that there is none and the error says each of inErr.
func checkCommand(t *testing.T, what string, got []string, err error, want []string, inErr ...string) {
	t.Helper()
	if want != nil {
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %q, %v; want %q", what, got, err, want)
		}
		return
	}
	if err == nil {
		t.Fatalf("%s = %q, want an error", what, got)
	}
	for _, text := range inErr {
		if !strings.Contains(err.Error(), text) {
			t.Fatalf("%s: %v; want it to say %q", what, err, text)
		}
	}
}

func TestASlopcopInjectedIntoAPipxToolIsChangedWithoutThatTool(t *testing.T) {
	type changes = map[string]any
	inject := []string{"pipx", "inject", "--force", "--include-apps", "tox", "brokk-slopcop==0.0.28"}
	uninject := []string{"pipx", "uninject", "tox", "brokk-slopcop"}
	for _, test := range []struct {
		name          string
		record        map[string]any // nil when pipx did not inject it
		elsewhere     bool           // pipx uses another home here
		upgrade       []string
		upgradeSays   string
		uninstall     []string
		uninstallSays string
	}{
		{name: "injected by name", record: changes{}, upgrade: inject, uninstall: uninject},
		{name: "injected at a release", record: changes{"package_or_url": "brokk-slopcop==0.0.27"}, upgrade: inject, uninstall: uninject},
		{name: "without its apps", record: changes{"include_apps": false},
			upgrade: []string{"pipx", "inject", "--force", "tox", "brokk-slopcop==0.0.28"}, uninstall: uninject},
		{name: "with the tool's suffix", record: changes{"suffix": "_x"},
			upgrade: []string{"pipx", "inject", "--force", "--include-apps", "--with-suffix", "tox", "brokk-slopcop==0.0.28"}, uninstall: uninject},
		{name: "pinned", record: changes{"pinned": true}, upgradeSays: "pipx pins this slopcop", uninstall: uninject},
		{name: "with pip arguments", record: changes{"pip_args": []string{"--index-url", "https://user:secret@example.com"}}, upgradeSays: "(pip_args in ", uninstall: uninject},
		{name: "from a wheel", record: changes{"package_or_url": "/tmp/brokk_slopcop-0.0.1.whl"}, upgradeSays: "(package_or_url in ", uninstall: uninject},
		{name: "with a version range", record: changes{"package_or_url": "brokk-slopcop<0.0.28"}, upgradeSays: "(package_or_url in ", uninstall: uninject},
		{name: "not by pipx inject",
			upgradeSays:   "pipx runpip tox install --upgrade brokk-slopcop==0.0.28",
			uninstallSays: "pipx runpip tox uninstall brokk-slopcop"},
		{name: "in another home", record: changes{}, elsewhere: true, upgradeSays: "it would upgrade another copy", uninstallSays: "it would uninstall another copy"},
	} {
		// A home whose path names pipx, and one whose path does not.
		for _, folder := range []string{"pipx", "apps"} {
			t.Run(test.name+" in "+folder, func(t *testing.T) {
				home := filepath.Join(t.TempDir(), folder)
				binary := hostedBinary(t, filepath.Join(home, "venvs", "tox"), pipxMetadata, pipxMetadataJSON(t, "tox", test.record))
				used := home
				if test.elsewhere {
					used = t.TempDir()
				}
				withProbe(t, func(argv []string) (string, error) {
					if argv[0] != "pipx" {
						return "", errors.New("unexpected query")
					}
					return used, nil
				})
				if got := ChannelOf(binary); got != Pipx {
					t.Fatalf("ChannelOf = %v, want Pipx", got)
				}
				upgradeSays, uninstallSays := []string{test.upgradeSays}, []string{test.uninstallSays}
				if test.elsewhere {
					env := []string{"PIPX_HOME=" + home}
					upgradeSays = append(upgradeSays, envCommandLine(env, inject, runtime.GOOS))
					uninstallSays = append(uninstallSays, envCommandLine(env, uninject, runtime.GOOS))
				}
				got, err := PackageUpgrade(binary, "v0.0.28")
				checkCommand(t, "PackageUpgrade", got, err, test.upgrade, upgradeSays...)
				if err != nil && strings.Contains(err.Error(), "secret") {
					t.Fatalf("the error shows the pip arguments: %v", err)
				}
				got, err = PackageUninstall(binary)
				checkCommand(t, "PackageUninstall", got, err, test.uninstall, uninstallSays...)
				if got := upgradeCommand(binary); got != "slopcop update" {
					t.Fatalf("upgradeCommand = %q", got)
				}
			})
		}
	}
}

func TestAnUnreadablePipxRecordRunsNothing(t *testing.T) {
	// Even under slopcop's name, which a suffix can give another tool.
	for _, name := range []string{"tox", "brokk-slopcop"} {
		for record, says := range map[string]string{"{": "cannot read what pipx installed in", "{}": "pipx did not inject it there"} {
			home := t.TempDir()
			binary := hostedBinary(t, filepath.Join(home, "venvs", name), pipxMetadata, record)
			withProbe(t, func([]string) (string, error) { return home, nil })
			got, err := PackageUpgrade(binary, "v0.0.28")
			checkCommand(t, "PackageUpgrade", got, err, nil, says)
			got, err = PackageUninstall(binary)
			checkCommand(t, "PackageUninstall", got, err, nil, says)
		}
	}
}

func TestAPipxInstallOfSlopcopWithASuffixIsItsOwn(t *testing.T) {
	home := t.TempDir()
	binary := hostedBinary(t, filepath.Join(home, "venvs", "brokk-slopcop-x"), pipxMetadata, pipxMetadataJSON(t, "brokk-slopcop", nil))
	withProbe(t, func([]string) (string, error) { return home, nil })
	got, err := PackageUpgrade(binary, "v0.0.28")
	checkCommand(t, "PackageUpgrade", got, err, []string{"pipx", "upgrade", "brokk-slopcop-x"})
	got, err = PackageUninstall(binary)
	checkCommand(t, "PackageUninstall", got, err, []string{"pipx", "uninstall", "brokk-slopcop-x"})
	if got := upgradeCommand(binary); got != "pipx upgrade brokk-slopcop-x" {
		t.Fatalf("upgradeCommand = %q", got)
	}
}

func TestASlopcopAddedToAUVToolIsChangedWithoutThatTool(t *testing.T) {
	const fromSlopcop = `{ name = "slopcop", install-path = "BIN/slopcop", from = "brokk-slopcop" },`
	for _, test := range []struct {
		name         string
		requirements string // after the tool's own
		entrypoints  string // after the tool's own
		rest         string
		shows        string // the site uv pip finds the package in; "" for this one
		runs         bool   // the upgrade runs
		upgradeSays  string
		// what the uninstall names; "" for uv tool install tox
		uninstallSays string
	}{
		{name: "by name", requirements: `{ name = "brokk-slopcop" },`, runs: true},
		{name: "with its executable", requirements: `{ name = "brokk-slopcop" }, { name = "brokk-slopcop" },`, entrypoints: fromSlopcop, runs: true},
		{name: "at a version", requirements: `{ name = "brokk-slopcop", specifier = "==0.0.27" }, { name = "brokk-slopcop" },`, entrypoints: fromSlopcop,
			upgradeSays: "uv tool install tox --with brokk-slopcop==0.0.28 --with-executables-from brokk-slopcop"},
		{name: "beside other packages", rest: `python = "3.12"`,
			requirements: `{ name = "rich", extras = ["jupyter"], specifier = "==13.0" }, { name = "black" }, { name = "brokk-slopcop", specifier = "==0.0.27" }, { name = "black" },`,
			entrypoints:  `{ name = "black", install-path = "BIN/black", from = "black" }, { name = "blackd", install-path = "BIN/blackd", from = "black" },`,
			upgradeSays: "uv tool install --python 3.12 tox --with " + quoteArg("rich[jupyter]==13.0", runtime.GOOS) +
				" --with black --with brokk-slopcop==0.0.28 --with-executables-from black",
			uninstallSays: "uv tool install --python 3.12 tox --with " + quoteArg("rich[jupyter]==13.0", runtime.GOOS) +
				" --with black --with-executables-from black"},
		{name: "with constraints", requirements: `{ name = "brokk-slopcop" },`, rest: `constraints = [{ name = "rich", specifier = "<14" }]`,
			upgradeSays: "(constraints in ", uninstallSays: "Run the uv tool install command that installed tox, without brokk-slopcop"},
		{name: "with an index", requirements: `{ name = "brokk-slopcop" },`, rest: "[tool.options]\nindex-url = \"https://user:secret@example.com\"",
			upgradeSays: "(index-url in ", uninstallSays: "Run the uv tool install command that installed tox, without brokk-slopcop"},
		{name: "from a folder", requirements: `{ name = "brokk-slopcop", directory = "/src/slopcop" },`,
			upgradeSays: "uv tool install tox --with brokk-slopcop==0.0.28"},
		{name: "beside a package from git", requirements: `{ name = "black", git = "https://example.com/black" }, { name = "brokk-slopcop", specifier = "==0.0.27" },`,
			upgradeSays: "with --with brokk-slopcop==0.0.28", uninstallSays: "Run the uv tool install command that installed tox, without brokk-slopcop"},
		{name: "not by uv tool", requirements: "", upgradeSays: "tox may depend on it", uninstallSays: " uninstall --directory "},
		{name: "where uv pip does not look", requirements: `{ name = "brokk-slopcop" },`, shows: "elsewhere", upgradeSays: "--no-config brokk-slopcop==0.0.28"},
	} {
		for _, folder := range []string{filepath.Join("uv", "tools"), "apps"} {
			t.Run(test.name+" in "+folder, func(t *testing.T) {
				root := t.TempDir()
				home, bin := filepath.Join(root, folder), filepath.Join(root, "bin")
				if err := os.MkdirAll(bin, 0o755); err != nil {
					t.Fatal(err)
				}
				env := filepath.Join(home, "tox")
				receipt := "[tool]\nrequirements = [{ name = \"tox\" }," + test.requirements + "]\n" +
					"entrypoints = [{ name = \"tox\", install-path = \"BIN/tox\", from = \"tox\" }," + test.entrypoints + "]\n" + test.rest + "\n"
				binary := hostedBinary(t, env, uvReceiptFile, strings.ReplaceAll(receipt, "BIN", filepath.ToSlash(bin)))
				withProbe(t, func(argv []string) (string, error) {
					switch strings.Join(argv, " ") {
					case "uv tool dir":
						return home, nil
					case "uv tool dir --bin":
						return bin, nil
					case strings.Join(uvPip(env, "show", "brokk-slopcop"), " "):
						if test.shows != "" {
							return "Name: brokk-slopcop\nLocation: " + filepath.Join(root, test.shows), nil
						}
						return "Name: brokk-slopcop\nVersion: 0.0.27\nLocation: " + pipSitePackages(binary) + "\nRequires:", nil
					}
					return "", errors.New("unexpected query")
				})
				if got := ChannelOf(binary); got != UV {
					t.Fatalf("ChannelOf = %v, want UV", got)
				}
				var upgrade []string
				if test.runs {
					upgrade = []string{"uv", "pip", "install", "--directory", env, "--python", env, "brokk-slopcop==0.0.28"}
				}
				got, err := PackageUpgrade(binary, "v0.0.28")
				checkCommand(t, "PackageUpgrade", got, err, upgrade, test.upgradeSays)
				if err != nil && strings.Contains(err.Error(), "secret") {
					t.Fatalf("the error shows the index: %v", err)
				}
				// Removing it means installing the tool again: named, never run.
				got, err = PackageUninstall(binary)
				uninstallSays := test.uninstallSays
				if uninstallSays == "" {
					uninstallSays = "without it: uv tool install tox"
				}
				checkCommand(t, "PackageUninstall", got, err, nil, uninstallSays)
				if test.uninstallSays == "" && !strings.HasSuffix(err.Error(), uninstallSays) {
					t.Fatalf("PackageUninstall: %v; want it to end with %q", err, uninstallSays)
				}
				if got := upgradeCommand(binary); got != "slopcop update" {
					t.Fatalf("upgradeCommand = %q", got)
				}
			})
		}
	}
}

func TestAUVToolInAnotherHomeIsInstalledAgainWhereItIs(t *testing.T) {
	root := t.TempDir()
	home, bin, other := filepath.Join(root, "apps"), filepath.Join(root, "bin"), filepath.Join(root, "other")
	for _, dir := range []string{bin, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	binary := hostedBinary(t, filepath.Join(home, "tox"), uvReceiptFile, `[tool]
requirements = [{ name = "tox" }, { name = "brokk-slopcop" }]
entrypoints = [{ name = "tox", install-path = "`+filepath.ToSlash(filepath.Join(bin, "tox"))+`", from = "tox" }]
`)
	withProbe(t, func([]string) (string, error) { return other, nil })
	got, err := PackageUninstall(binary)
	// uv would move tox's executables to its own folder without the second.
	want := envCommandLine([]string{"UV_TOOL_DIR=" + home, "UV_TOOL_BIN_DIR=" + bin}, []string{"uv", "tool", "install", "tox"}, runtime.GOOS)
	checkCommand(t, "PackageUninstall", got, err, nil, want)
}

func TestAToolWithSlopcopsFolderNameIsNotSlopcop(t *testing.T) {
	home := t.TempDir()
	// pipx install --suffix=-slopcop brokk, then slopcop injected into it.
	binary := hostedBinary(t, filepath.Join(home, "venvs", "brokk-slopcop"), pipxMetadata, pipxMetadataJSON(t, "brokk", map[string]any{}))
	withProbe(t, func([]string) (string, error) { return home, nil })
	got, err := PackageUninstall(binary)
	checkCommand(t, "PackageUninstall", got, err, []string{"pipx", "uninject", "brokk-slopcop", "brokk-slopcop"})
}

func TestASlopcopAnotherPackageDependsOnIsLeftToTheTool(t *testing.T) {
	for _, test := range []struct {
		metadata string
		depends  bool
	}{
		{"Name: black\nRequires-Dist: brokk-slopcop>=0.0.1\n\nText\n", true},
		{"Name: black\r\nRequires-Dist: Brokk_Slopcop\r\n\r\nText\r\n", true},
		{"Name: black\nRequires-Dist: brokk-slopcop (<1) ; extra == 'x'\n", true},
		{"Name: black\nRequires-Dist: brokk-slopcop-extras\n\nRequires-Dist: brokk-slopcop\n", false},
	} {
		// A folder name that a glob would read as a pattern.
		home := filepath.Join(t.TempDir(), "tools[1]")
		env := filepath.Join(home, "venvs", "tox")
		pipxBinary := hostedBinary(t, env, pipxMetadata, pipxMetadataJSON(t, "tox", map[string]any{}))
		uvBinary := hostedBinary(t, filepath.Join(home, "tox"), uvReceiptFile, "[tool]\nrequirements = [{ name = \"tox\" }, { name = \"brokk-slopcop\" }]\n")
		withProbe(t, func(argv []string) (string, error) {
			if argv[1] == "pip" {
				return "Location: " + pipSitePackages(uvBinary), nil
			}
			return home, nil
		})
		for _, binary := range []string{pipxBinary, uvBinary} {
			metadata := filepath.Join(pipSitePackages(binary), "black-1.0.dist-info", "METADATA")
			touch(t, metadata)
			if err := os.WriteFile(metadata, []byte(test.metadata), 0o644); err != nil {
				t.Fatal(err)
			}
			const says = "black depends on it"
			if _, err := PackageUpgrade(binary, "v0.0.28"); (err != nil && strings.Contains(err.Error(), says)) != test.depends {
				t.Errorf("with %q PackageUpgrade(%s): %v", test.metadata, binary, err)
			}
			if _, err := PackageUninstall(binary); (err != nil && strings.Contains(err.Error(), says)) != test.depends {
				t.Errorf("with %q PackageUninstall(%s): %v", test.metadata, binary, err)
			}
		}
	}
}
