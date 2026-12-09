package gitx

import "strings"

// MaxCheckLockfileBytes is the largest lockfile the hosted check is sent in
// place of MaxCheckDataBytes: a lockfile is what the dependency check reads,
// not data, and one this size still fits the service's change budget whole.
const MaxCheckLockfileBytes int64 = 2 << 20

// lockfileNames are the lockfiles the hosted dependency check reads, or will
// read, by file name at any depth. The service decides which it inventories;
// sending one it does not read costs only its diff.
var lockfileNames = map[string]bool{
	"package-lock.json":   true,
	"npm-shrinkwrap.json": true,
	"Cargo.lock":          true,
	"poetry.lock":         true,
	"uv.lock":             true,
	"Pipfile.lock":        true,
	"gradle.lockfile":     true,
	"packages.lock.json":  true,
	"Gemfile.lock":        true,
	"composer.lock":       true,
	"go.sum":              true,
}

// IsDependencyLockfile reports whether name is a lockfile the hosted
// dependency check reads. The hosted check is sent such a file even when
// .bifrostignore or [check] exclude keeps it out of checks: the service
// leaves it out of every other policy itself, and only the dependency check
// reads it. A lockfile under node_modules is installed output, not the
// project's, and is left to the exclusions.
func IsDependencyLockfile(name string) bool {
	base := name[strings.LastIndexByte(name, '/')+1:]
	if !lockfileNames[base] {
		return false
	}
	return !strings.HasPrefix(name, "node_modules/") && !strings.Contains(name, "/node_modules/")
}
