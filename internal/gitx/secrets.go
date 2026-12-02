package gitx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// A check never sends an untracked file whose name says it holds credentials,
// such as a .env file or a private key, unless --include names it: no
// .gitignore line has kept it out yet, and once sent it cannot be taken back.
// A tracked file is sent as it is, since it is already in the repository's
// history.

// secretNames are base names, lowercased, that hold credentials.
var secretNames = map[string]bool{
	".env":               true,
	".envrc":             true,
	".netrc":             true,
	"_netrc":             true,
	".git-credentials":   true,
	".htpasswd":          true,
	".pgpass":            true,
	".dockercfg":         true,
	"credentials":        true,
	"credentials.json":   true,
	"credentials.yml":    true,
	"credentials.yaml":   true,
	"secrets.json":       true,
	"secrets.yml":        true,
	"secrets.yaml":       true,
	"secrets.toml":       true,
	"terraform.tfvars":   true,
	"terraform.tfstate":  true,
	"master.key":         true,
	".vault-token":       true,
	"application.secret": true,
}

// secretExtensions are lowercased extensions of key and certificate stores.
var secretExtensions = map[string]bool{
	".pem":      true,
	".key":      true,
	".p12":      true,
	".pfx":      true,
	".jks":      true,
	".keystore": true,
	".p8":       true,
	".ppk":      true,
	".kdbx":     true,
	".tfvars":   true,
}

// sshKey matches OpenSSH private key names; the .pub halves are public.
var sshKey = regexp.MustCompile(`^id_(rsa|dsa|ecdsa|ed25519)`)

// envTemplates are .env files written to be shared.
var envTemplates = []string{"example", "sample", "template", "dist", "defaults"}

// tokenConfigs are package-manager configs that hold a secret only when they
// carry a token or password, which the pattern finds.
var tokenConfigs = map[string]*regexp.Regexp{
	".npmrc":      regexp.MustCompile(`(?im)(_authtoken|_auth|_password)["']?\s*=`),
	".yarnrc.yml": regexp.MustCompile(`(?im)["']?npmauth(token|ident)["']?\s*:`),
	".pypirc":     regexp.MustCompile(`(?im)^\s*["']?password["']?\s*[=:]`),
}

// IsSecretFile reports whether the repository-relative file at name looks
// like it holds credentials. read returns its content, for the configs that
// hold a secret only when they carry a token; it may be nil, and a file it
// cannot read is taken to hold one.
func IsSecretFile(name string, read func() ([]byte, error)) bool {
	base := strings.ToLower(path.Base(filepath.ToSlash(name)))
	if secretNames[base] {
		return true
	}
	if strings.HasPrefix(base, ".env") {
		// .env.local, .env-production, .envproduction; templates such as
		// .env.example are written to be shared.
		suffix := strings.TrimLeft(base[len(".env"):], ".-_")
		for _, t := range envTemplates {
			if suffix == t {
				return false
			}
		}
		return true
	}
	if strings.HasSuffix(base, ".env") && !strings.HasSuffix(base, ".example.env") && !strings.HasSuffix(base, ".sample.env") {
		// local.env, production.env
		return true
	}
	if sshKey.MatchString(base) {
		return !strings.HasSuffix(base, ".pub")
	}
	if secretExtensions[path.Ext(base)] {
		return true
	}
	if strings.HasPrefix(base, "client_secret") && strings.HasSuffix(base, ".json") {
		return true
	}
	if pattern, ok := tokenConfigs[base]; ok {
		if read == nil {
			return true
		}
		data, err := read()
		return err != nil || pattern.Match(data)
	}
	return false
}

// UntrackedSecretFiles lists the untracked files an ignore rule does not
// exclude whose names, or for some configs whose content, say they hold
// credentials. Paths are repository-relative with forward slashes. Content is
// read from the index env names, when it names one, so that it is the content
// captured there; otherwise from disk.
func UntrackedSecretFiles(root string, env []string) ([]string, error) {
	out, err := RunBytes(root, nil, "-c", "core.quotePath=false", "ls-files", "-z", "--others", "--exclude-standard", "--full-name", "--", ":/")
	if err != nil {
		return nil, err
	}
	var secrets []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		name := string(entry)
		if name == "" {
			continue
		}
		read := func() ([]byte, error) {
			return readCapped(filepath.Join(root, filepath.FromSlash(name)), secretScanLimit)
		}
		if env != nil {
			read = func() ([]byte, error) { return readIndexed(root, env, name, secretScanLimit) }
		}
		if IsSecretFile(name, read) {
			secrets = append(secrets, name)
		}
	}
	return secrets, nil
}

// secretScanLimit is the most of a config the scan reads.
const secretScanLimit = 1 << 20

// readIndexed reads the content the index in env holds for name, of at most
// limit bytes.
func readIndexed(root string, env []string, name string, limit int64) ([]byte, error) {
	size, err := RunBytes(root, env, "cat-file", "-s", ":"+name)
	if err != nil {
		return nil, err
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(size)), 10, 64); err != nil || n > limit {
		return nil, errTooLong
	}
	return RunBytes(root, env, "cat-file", "blob", ":"+name)
}

// errTooLong marks a config too long to scan whole, which is then taken to
// hold a token.
var errTooLong = errors.New("too long to scan")

// readCapped reads a file of at most limit bytes.
func readCapped(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var b bytes.Buffer
	if _, err = b.ReadFrom(io.LimitReader(f, limit+1)); err != nil {
		return nil, err
	}
	if int64(b.Len()) > limit {
		return nil, errTooLong
	}
	return b.Bytes(), nil
}

// KeepIn keeps the secret-looking files that tree holds, so that recomputing
// the working tree a check captured with --include gives the same tree. It is
// nil when tree is empty.
func KeepIn(root, tree string) SecretKeeper {
	if tree == "" {
		return nil
	}
	return func(paths []string) (map[string]bool, error) {
		kept := map[string]bool{}
		for _, chunk := range chunks(paths, 256) {
			args := append([]string{"--literal-pathspecs", "-c", "core.quotePath=false", "ls-tree", "-r", "-z", "--name-only", "--full-tree", tree, "--"}, chunk...)
			out, err := RunBytes(root, nil, args...)
			if err != nil {
				return nil, err
			}
			for _, name := range bytes.Split(out, []byte{0}) {
				if len(name) > 0 {
					kept[string(name)] = true
				}
			}
		}
		return kept, nil
	}
}
