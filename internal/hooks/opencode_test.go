package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// installOpenCode makes OpenCode's configuration directory under home, with
// a plugin and configuration of the user's own, and returns it.
func installOpenCode(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, ".config", "opencode")
	writeConfig(t, filepath.Join(dir, "plugins", "mine.js"), "export const Mine = async () => ({})\n")
	writeConfig(t, filepath.Join(dir, "opencode.json"), `{"plugin":["opencode-wakatime"]}`)
	return dir
}

func TestInstallWritesTheOpenCodePluginAndRemoveTakesOnlyIt(t *testing.T) {
	home := isolateHome(t)
	dir := installOpenCode(t, home)
	plugin := filepath.Join(dir, "plugins", "slopcop.js")

	result, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(result.ChangedPaths, plugin) || !slices.Contains(result.Installed, "opencode") || !slices.Contains(result.Gates, "opencode") {
		t.Fatalf("result = %+v", result)
	}
	if !bytes.Equal(readConfig(t, plugin), openCodePlugin) {
		t.Fatal("the plugin file is not the bundled plugin")
	}
	if p := Find()["opencode"]; !p.Configured || !p.Stop || !p.Gate || p.NeedsTrust {
		t.Fatalf("Find = %+v", p)
	}
	if !GateInstalled("") {
		t.Fatal("GateInstalled = false with the OpenCode plugin installed")
	}

	again, err := Install()
	if err != nil || slices.Contains(again.ChangedPaths, plugin) || !slices.Contains(again.Installed, "opencode") {
		t.Fatalf("second install = %+v, %v", again, err)
	}

	removed, err := Remove()
	if err != nil || !slices.Contains(removed.ChangedPaths, plugin) {
		t.Fatalf("remove = %+v, %v", removed, err)
	}
	if _, err := os.Stat(plugin); !os.IsNotExist(err) {
		t.Fatalf("stat plugin after remove: %v", err)
	}
	if string(readConfig(t, filepath.Join(dir, "plugins", "mine.js"))) != "export const Mine = async () => ({})\n" ||
		string(readConfig(t, filepath.Join(dir, "opencode.json"))) != `{"plugin":["opencode-wakatime"]}` {
		t.Fatal("remove changed the user's own plugin or configuration")
	}
	if p := Find()["opencode"]; !p.Configured || p.Stop || p.Gate {
		t.Fatalf("Find after remove = %+v", p)
	}
	if again, err := Remove(); err != nil || slices.Contains(again.ChangedPaths, plugin) {
		t.Fatalf("second remove = %+v, %v", again, err)
	}
}

func TestInstallReplacesAnOlderOpenCodePlugin(t *testing.T) {
	home := isolateHome(t)
	dir := installOpenCode(t, home)
	plugin := filepath.Join(dir, "plugins", "slopcop.js")
	writeConfig(t, plugin, "// "+openCodePluginMarker+" from an older release\n")

	result, err := Install()
	if err != nil || !slices.Contains(result.ChangedPaths, plugin) || !bytes.Equal(readConfig(t, plugin), openCodePlugin) {
		t.Fatalf("install = %+v, %v", result, err)
	}
}

func TestInstallLeavesAUsersOwnSlopcopPluginAlone(t *testing.T) {
	home := isolateHome(t)
	dir := installOpenCode(t, home)
	plugin := filepath.Join(dir, "plugins", "slopcop.js")
	writeConfig(t, plugin, "export const Mine = async () => ({})\n")

	result, err := Install()
	if err == nil || !strings.Contains(err.Error(), "not SlopCop's plugin") || slices.Contains(result.Installed, "opencode") {
		t.Fatalf("install = %+v, %v", result, err)
	}
	// The other harnesses are installed all the same.
	if !slices.Contains(result.Installed, "claude") {
		t.Fatalf("install = %+v", result)
	}
	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	if string(readConfig(t, plugin)) != "export const Mine = async () => ({})\n" {
		t.Fatal("install or remove changed the user's own slopcop.js")
	}
}

func TestInstallFollowsXDGConfigHomeAndSkipsAMissingOpenCode(t *testing.T) {
	home := isolateHome(t)
	result, err := Install()
	if err != nil || slices.Contains(result.Installed, "opencode") {
		t.Fatalf("install without OpenCode = %+v, %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "opencode")); !os.IsNotExist(err) {
		t.Fatalf("install created OpenCode's directory: %v", err)
	}

	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.MkdirAll(filepath.Join(config, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readConfig(t, filepath.Join(config, "opencode", "plugins", "slopcop.js")), openCodePlugin) {
		t.Fatal("the plugin is not under XDG_CONFIG_HOME")
	}
}

func TestTheOpenCodePluginCarriesItsMarker(t *testing.T) {
	if !bytes.Contains(openCodePlugin, []byte(openCodePluginMarker)) {
		t.Fatal("the bundled plugin lacks its marker, so install would refuse to update it and remove would leave it")
	}
}

// A plugin linked from a dotfiles copy is installed through the link, and
// removed by removing the link, which leaves the copy and lets init install
// again.
func TestTheOpenCodePluginThroughASymbolicLink(t *testing.T) {
	home := isolateHome(t)
	dir := installOpenCode(t, home)
	plugin := filepath.Join(dir, "plugins", "slopcop.js")
	copy := filepath.Join(t.TempDir(), "slopcop.js")
	writeConfig(t, copy, "// "+openCodePluginMarker+" from an older release\n")
	if err := os.Symlink(copy, plugin); err != nil {
		t.Skipf("symlink: %v", err)
	}

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readConfig(t, copy), openCodePlugin) {
		t.Fatal("install did not write through the link")
	}
	if _, err := Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(plugin); !os.IsNotExist(err) {
		t.Fatalf("lstat the link after remove: %v", err)
	}
	if !bytes.Equal(readConfig(t, copy), openCodePlugin) {
		t.Fatal("remove deleted the file the link pointed at")
	}
	if result, err := Install(); err != nil || !slices.Contains(result.Installed, "opencode") {
		t.Fatalf("install after remove = %+v, %v", result, err)
	}
}

// A file where the plugin goes that cannot be read may be SlopCop's or the
// user's own: it is named, not deleted and not taken for an install.
func TestAnOpenCodePluginThatCannotBeRead(t *testing.T) {
	home := isolateHome(t)
	plugin := filepath.Join(installOpenCode(t, home), "plugins", "slopcop.js")
	if len(Holding()) != 0 || len(Unreadable()) != 0 {
		t.Fatalf("before: Holding %v, Unreadable %v", Holding(), Unreadable())
	}
	// A directory fails to read on every platform, and for root.
	if err := os.Mkdir(plugin, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Holding(); !slices.Equal(got, []string{"opencode"}) {
		t.Fatalf("Holding = %v", got)
	}
	if got := Unreadable(); !slices.Equal(got, []string{plugin}) {
		t.Fatalf("Unreadable = %v", got)
	}
	if GateInstalled("") || Find()["opencode"].Stop {
		t.Fatal("a plugin that cannot be read counts as installed")
	}
	if _, err := Remove(); err == nil || !strings.Contains(err.Error(), plugin) {
		t.Fatalf("Remove = %v, want an error naming the plugin", err)
	}
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("Remove deleted a file it could not read: %v", err)
	}
}
