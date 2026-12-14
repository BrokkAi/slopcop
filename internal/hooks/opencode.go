package hooks

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OpenCode has no command hooks. It loads every .js and .ts file in the
// plugins directory of its configuration directory as an in-process plugin,
// without asking (packages/opencode/src/config/plugin.ts at v1.18.26), so
// SlopCop's Stop hook and push gate are one plugin file of its own there,
// which hands each event to slopcop. The user's own plugins and opencode.json
// are never touched.

//go:embed opencode/slopcop.js
var openCodePlugin []byte

// openCodePluginMarker is in every release's plugin file, and tells it from a
// file of the same name the user wrote.
const openCodePluginMarker = "slopcop-opencode-plugin"

// openCodeDir is OpenCode's user configuration directory: XDG_CONFIG_HOME's
// opencode directory, or ~/.config/opencode, on every platform, as the
// xdg-basedir package OpenCode uses has it. "" when it cannot be told.
func openCodeDir() string {
	if config := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); config != "" {
		return filepath.Join(config, "opencode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "opencode")
}

// openCodePluginPath is where SlopCop's plugin goes in dir.
func openCodePluginPath(dir string) string {
	return filepath.Join(dir, "plugins", "slopcop.js")
}

// reconcileOpenCode writes or removes SlopCop's plugin in OpenCode's
// configuration directory, when OpenCode is installed here. It returns the
// plugin file when it changed it, and whether OpenCode is installed. A file
// of that name without SlopCop's marker is the user's, and is left alone.
func reconcileOpenCode(install bool) (string, bool, error) {
	dir := openCodeDir()
	if dir == "" {
		return "", false, nil
	}
	present, err := harnessDirExists(dir)
	if err != nil || !present {
		return "", false, err
	}
	path := openCodePluginPath(dir)
	// A plugin linked from elsewhere, as dotfiles often are, is written
	// where the link points, so the link survives.
	target, err := resolveLink(path)
	if err != nil {
		return "", true, err
	}
	data, err := os.ReadFile(target)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		if !install {
			// Without its marker in sight the file may be the user's
			// own, so it is named, not deleted.
			return "", true, fmt.Errorf("read %s: %w; if it is SlopCop's plugin, delete it by hand", path, err)
		}
		return "", true, fmt.Errorf("read %s: %w", path, err)
	}
	if exists && !bytes.Contains(data, []byte(openCodePluginMarker)) {
		if install {
			return "", true, fmt.Errorf("%s is not SlopCop's plugin; move it aside and run slopcop init again", path)
		}
		return "", true, nil
	}
	if !install {
		if !exists {
			return "", true, nil
		}
		// The plugin goes, not a file a link to it points at: that copy
		// is the user's, and removing it would leave the link dangling.
		if err := os.Remove(path); err != nil {
			return "", true, fmt.Errorf("remove %s: %w", path, err)
		}
		return path, true, nil
	}
	if exists && bytes.Equal(data, openCodePlugin) {
		return "", true, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", true, fmt.Errorf("create %s: %w", filepath.Dir(target), err)
	}
	if err := writeAtomic(target, openCodePlugin, 0o644); err != nil {
		return "", true, err
	}
	return path, true, nil
}

// openCodePluginInstalled reports whether OpenCode's configuration directory
// holds SlopCop's plugin, from this release or another.
func openCodePluginInstalled() bool {
	dir := openCodeDir()
	if dir == "" {
		return false
	}
	data, err := os.ReadFile(openCodePluginPath(dir))
	return err == nil && bytes.Contains(data, []byte(openCodePluginMarker))
}

// openCodePluginUnreadable reports whether a file is where SlopCop's plugin
// goes but cannot be read, so whether it is SlopCop's cannot be told.
func openCodePluginUnreadable() bool {
	dir := openCodeDir()
	if dir == "" {
		return false
	}
	if present, err := harnessDirExists(dir); err != nil || !present {
		return err != nil
	}
	_, err := os.ReadFile(openCodePluginPath(dir))
	return err != nil && !errors.Is(err, fs.ErrNotExist)
}

// openCodePresence is what Find reports for OpenCode: its plugin is both the
// Stop hook and the push gate.
func openCodePresence() Presence {
	dir := openCodeDir()
	if dir == "" {
		return Presence{}
	}
	configured, _ := harnessDirExists(dir)
	installed := openCodePluginInstalled()
	return Presence{Configured: configured, Stop: installed, Gate: installed}
}
