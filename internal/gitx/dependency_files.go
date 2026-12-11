package gitx

import (
	"strings"
)

// MaxCheckLockfilePatchBytes is the most the patches of the lockfiles the
// hosted check is sent past the exclusions or the size filter may take
// together: half the service's change budget, so the rest of the change
// still fits. A lockfile update sends its diff, so a lockfile of any size can
// usually be sent.
const MaxCheckLockfilePatchBytes int64 = 2 << 20

// lockfileNames are the lockfiles the hosted dependency check reads, or will
// read, by file name at any depth. The service decides which it inventories;
// sending one it does not read costs only its diff.
var lockfileNames = map[string]bool{
	"package-lock.json":   true,
	"npm-shrinkwrap.json": true,
	"yarn.lock":           true,
	"pnpm-lock.yaml":      true,
	"bun.lock":            true,
	"bun.lockb":           true, // binary: the service names it unsupported
	"Cargo.lock":          true,
	"poetry.lock":         true,
	"uv.lock":             true,
	"Pipfile.lock":        true,
	"gradle.lockfile":     true,
	"packages.lock.json":  true,
	"Gemfile.lock":        true,
	"composer.lock":       true,
	"go.mod":              true, // Go reads go.mod and go.work, not go.sum
	"go.work":             true,
}

// IsDependencyLockfile reports whether name is a lockfile the hosted
// dependency check reads. The hosted check is sent such a file even when
// .bifrostignore or [check] exclude keeps it out of checks by a file-name
// pattern such as Cargo.lock or *.lock, as repositories exclude lockfiles as
// generated files: the service leaves it out of every other policy itself,
// and only the dependency check reads it. One kept out by its directory, as
// under fixtures/**, stays out (see FilterCheckTree). A lockfile under
// node_modules is installed output, not the project's, and is left to the
// exclusions.
func IsDependencyLockfile(name string) bool {
	base := name[strings.LastIndexByte(name, '/')+1:]
	if !lockfileNames[base] {
		return false
	}
	return !strings.HasPrefix(name, "node_modules/") && !strings.Contains(name, "/node_modules/")
}

// pathPatchBytes is the size of the patch between base and tree for the one
// path name, as TreePatch writes and compacts it.
func pathPatchBytes(root, base, tree, name string) (int64, error) {
	patch, err := RunBytes(root, nil,
		"-c", "core.quotePath=false",
		"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--binary",
		"--full-index", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/",
		base, tree, "--", ":(literal)"+name,
	)
	if err != nil {
		return 0, err
	}
	// A deletion is sent without its old content.
	return int64(len(compactDeletions(patch))), nil
}
