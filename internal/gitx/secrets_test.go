package gitx

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestIsSecretFile(t *testing.T) {
	for name, want := range map[string]bool{
		".env":                        true,
		"app/.env.local":              true,
		".env.production":             true,
		"production.env":              true,
		".envrc":                      true,
		".env-production":             true,
		".env_staging":                true,
		".envproduction":              true,
		".env-example":                false,
		"environment.go":              false,
		".env.example":                false,
		".env.example.local":          true,
		"config/.env.template":        false,
		"certs/server.pem":            true,
		"tls.KEY":                     true,
		"keystore.p12":                true,
		"prod.tfvars":                 true,
		"id_rsa":                      true,
		"id_ed25519_work":             true,
		"id_rsa.pub":                  false,
		"id_rsa2":                     true,
		"id_ecdsa_sk":                 true,
		"credentials.json":            true,
		".aws/credentials":            true,
		"client_secret_123.apps.json": true,
		".netrc":                      true,
		".git-credentials":            true,
		"main.go":                     false,
		"envelope.go":                 false,
		"README.md":                   false,
		"keys.go":                     false,
	} {
		if got := IsSecretFile(name, nil); got != want {
			t.Errorf("IsSecretFile(%q) = %v, want %v", name, got, want)
		}
	}
	content := func(s string) func() ([]byte, error) { return func() ([]byte, error) { return []byte(s), nil } }
	for _, tc := range []struct {
		name, content string
		want          bool
	}{
		{".npmrc", "registry=https://registry.npmjs.org/\n", false},
		{".npmrc", "//registry.npmjs.org/:_authToken=npm_abc\n", true},
		{".npmrc", "\"//registry.npmjs.org/:_authToken\"=npm_abc\n", true},
		{".yarnrc.yml", "nodeLinker: node-modules\n", false},
		{".yarnrc.yml", "npmAuthToken: abc\n", true},
		{".yarnrc.yml", "\"npmAuthToken\": abc\n", true},
		{".yarnrc.yml", "npmScopes:\n  co:\n    'npmAuthIdent': user:pw\n", true},
		{".pypirc", "[pypi]\nusername = __token__\npassword = pypi-abc\n", true},
		{".pypirc", "[distutils]\nindex-servers = pypi\n", false},
	} {
		if got := IsSecretFile(tc.name, content(tc.content)); got != tc.want {
			t.Errorf("IsSecretFile(%q, %q) = %v, want %v", tc.name, tc.content, got, tc.want)
		}
	}
	unreadable := func() ([]byte, error) { return nil, errors.New("denied") }
	if !IsSecretFile(".npmrc", unreadable) {
		t.Error("an .npmrc that cannot be read should be taken to hold a token")
	}
}

func TestCaptureWorkingTreeWithholdsUntrackedSecrets(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, ".env.example", "TOKEN=\n")
	git(t, root, "add", ".env.example")
	git(t, root, "commit", "-qm", "template")
	base := strings.TrimSpace(git(t, root, "rev-parse", "HEAD"))
	// A tracked secret file was committed on purpose and is sent as it is.
	writeFile(t, root, "committed.pem", "old\n")
	git(t, root, "add", "committed.pem")
	git(t, root, "commit", "-qm", "key")
	writeFile(t, root, "committed.pem", "new\n")
	writeFile(t, root, ".env", "TOKEN=secret\n")
	writeFile(t, root, "deploy/id_rsa", "PRIVATE\n")
	writeFile(t, root, ".npmrc", "//registry.npmjs.org/:_authToken=npm_abc\n")
	writeFile(t, root, "kept.env", "KEEP=1\n")
	writeFile(t, root, "main.go", "package main\n")
	// Staged but not committed is still new: an accidental `git add .`
	// must not send it.
	writeFile(t, root, "staged.key", "STAGEDKEY\n")
	git(t, root, "add", "staged.key")
	// A config too long to scan whole counts as holding a token.
	writeFile(t, root, "pkg/.npmrc", "# "+strings.Repeat("x", 1<<20)+"\n_authToken=npm_late\n")
	writeFile(t, root, ".gitignore", "ignored.pem\n")
	writeFile(t, root, "ignored.pem", "ignored\n")

	keep := func(paths []string) (map[string]bool, error) {
		return map[string]bool{"kept.env": slices.Contains(paths, "kept.env")}, nil
	}
	snapshot, err := CaptureWorkingTree(root, nil, keep)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".env", ".npmrc", "deploy/id_rsa", "pkg/.npmrc", "staged.key"}; !slices.Equal(snapshot.Withheld, want) {
		t.Fatalf("Withheld = %q, want %q", snapshot.Withheld, want)
	}
	for _, tree := range []string{snapshot.Tree, snapshot.PatchTree} {
		files := gitNUL(t, root, "ls-tree", "-r", "-z", "--name-only", tree)
		for _, name := range []string{".env", ".npmrc", "deploy/id_rsa", "pkg/.npmrc", "staged.key", "ignored.pem"} {
			if slices.Contains(files, name) {
				t.Errorf("tree %s holds %s: %q", tree, name, files)
			}
		}
		for _, name := range []string{"main.go", "kept.env", "committed.pem", ".env.example"} {
			if !slices.Contains(files, name) {
				t.Errorf("tree %s lacks %s: %q", tree, name, files)
			}
		}
	}
	// A read-only recomputation keeps what the recorded tree kept, so an
	// override of a check run with --include names the same tree.
	if id, err := WorkingTreeID(root, KeepIn(root, snapshot.Tree)); err != nil || id != snapshot.Tree {
		t.Fatalf("WorkingTreeID with KeepIn = %s, %v; capture = %s", id, err, snapshot.Tree)
	}
	change, err := TreePatch(root, base, snapshot.PatchTree)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(change.Patch), "secret") || strings.Contains(string(change.Patch), "PRIVATE") || strings.Contains(string(change.Patch), "npm_abc") || strings.Contains(string(change.Patch), "STAGEDKEY") {
		t.Fatalf("patch carries a withheld file:\n%s", change.Patch)
	}
	// A selected policy file is sent even when its name looks like a secret.
	writeFile(t, root, ".slopcop/policies/token.key", "rule\n")
	snapshot, err = CaptureWorkingTree(root, []string{".slopcop/policies/token.key"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(snapshot.Withheld, ".slopcop/policies/token.key") || !slices.Contains(snapshot.Withheld, "kept.env") {
		t.Fatalf("Withheld = %q", snapshot.Withheld)
	}
	// The identity a read-only command computes agrees with the capture.
	id, err := WorkingTreeID(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id != snapshot.Tree {
		t.Fatalf("WorkingTreeID = %s, capture = %s", id, snapshot.Tree)
	}
}
