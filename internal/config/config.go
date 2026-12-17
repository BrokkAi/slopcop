// Package config stores the default service and the login for each service
// the CLI uses between runs.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const fileMode = 0o600

// DefaultServiceURL is the hosted service the CLI talks to when no flag,
// environment variable, or stored value names another one.
const DefaultServiceURL = "https://slopcop.com"

// Config is the per-user slopcop configuration. It lives outside any
// repository because it contains a credential.
type Config struct {
	// ServiceURL is the default service: the one a command talks to when
	// neither --service nor $SLOPCOP_SERVICE names another.
	ServiceURL string `json:"serviceUrl,omitempty"`
	// LegacyToken is the single credential older releases stored, for the
	// service ServiceURL names. Load and Save move it into Logins.
	LegacyToken string `json:"token,omitempty"`
	// Logins holds one credential per service, keyed by Origin, so a
	// credential is only ever sent to the service that issued it.
	Logins map[string]Login `json:"logins,omitempty"`
	// RepositoryWorkspaces says, per service (keyed by Origin) and per
	// repository (keyed by its canonical URL), which workspace a checkout
	// of that repository checks in, and bills, instead of the one the
	// login is bound to. It is kept apart from Logins so that signing in
	// again, or signing out, does not forget it.
	RepositoryWorkspaces map[string]map[string]RepositoryWorkspace `json:"repositoryWorkspaces,omitempty"`
	Mode                 string                                    `json:"mode,omitempty"`
	Review               *Review                                   `json:"review,omitempty"`
	Gate                 *Gate                                     `json:"gate,omitempty"`
}

// Login is the credential one service issued.
type Login struct {
	Token string `json:"token"`
}

// RepositoryWorkspace is the workspace one repository's checkouts check in.
// ID is what a request names; Name is the workspace's name when the mapping
// was made, kept only to say which workspace a stale mapping pointed at.
type RepositoryWorkspace struct {
	ID   string `json:"workspaceId"`
	Name string `json:"workspaceName,omitempty"`
}

// repositoryKey is the key a repository's mapping is stored under: its
// canonical URL, lowercased, since providers do not tell owner/name apart by
// case.
func repositoryKey(repoURL string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(repoURL), "/"))
}

// WorkspaceFor is the workspace mapped to the repository on the service, and
// whether there is one.
func (c Config) WorkspaceFor(serviceURL, repoURL string) (RepositoryWorkspace, bool) {
	mapped, ok := c.RepositoryWorkspaces[Origin(serviceURL)][repositoryKey(repoURL)]
	if !ok || strings.TrimSpace(mapped.ID) == "" {
		return RepositoryWorkspace{}, false
	}
	return mapped, true
}

// MapRepository makes checkouts of the repository check in the workspace on
// the service, replacing an earlier mapping.
func (c *Config) MapRepository(serviceURL, repoURL string, workspace RepositoryWorkspace) {
	if c.RepositoryWorkspaces == nil {
		c.RepositoryWorkspaces = map[string]map[string]RepositoryWorkspace{}
	}
	origin := Origin(serviceURL)
	if c.RepositoryWorkspaces[origin] == nil {
		c.RepositoryWorkspaces[origin] = map[string]RepositoryWorkspace{}
	}
	c.RepositoryWorkspaces[origin][repositoryKey(repoURL)] = workspace
}

// UnmapRepository drops the repository's mapping on the service and reports
// whether there was one.
func (c *Config) UnmapRepository(serviceURL, repoURL string) bool {
	origin, key := Origin(serviceURL), repositoryKey(repoURL)
	if _, mapped := c.RepositoryWorkspaces[origin][key]; !mapped {
		return false
	}
	delete(c.RepositoryWorkspaces[origin], key)
	if len(c.RepositoryWorkspaces[origin]) == 0 {
		delete(c.RepositoryWorkspaces, origin)
	}
	return true
}

// MappedRepositories lists the canonical URLs mapped on the service, sorted.
func (c Config) MappedRepositories(serviceURL string) []string {
	mapped := c.RepositoryWorkspaces[Origin(serviceURL)]
	urls := make([]string, 0, len(mapped))
	for repoURL := range mapped {
		urls = append(urls, repoURL)
	}
	sort.Strings(urls)
	return urls
}

// Origin is the key a service's login is stored under: its scheme and host,
// lowercased, with the port unless it is the scheme's default, and no path.
// An empty URL is the hosted default. A URL that does not parse is its own
// key, so it matches nothing but itself.
func Origin(serviceURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(serviceURL), "/")
	if trimmed == "" {
		return DefaultServiceURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
		return trimmed
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := parsed.Port()
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		host += ":" + port
	}
	return scheme + "://" + host
}

// DefaultService is the stored default service, or the hosted one.
func (c Config) DefaultService() string {
	if value := strings.TrimRight(strings.TrimSpace(c.ServiceURL), "/"); value != "" {
		return value
	}
	return DefaultServiceURL
}

// TokenFor is the credential stored for the service, or empty.
func (c Config) TokenFor(serviceURL string) string {
	return strings.TrimSpace(c.Logins[Origin(serviceURL)].Token)
}

// SetToken stores the credential the service issued, replacing only that
// service's earlier one.
func (c *Config) SetToken(serviceURL, token string) {
	if c.Logins == nil {
		c.Logins = map[string]Login{}
	}
	c.Logins[Origin(serviceURL)] = Login{Token: token}
}

// Forget drops the service's credential and reports whether one was stored.
func (c *Config) Forget(serviceURL string) bool {
	origin := Origin(serviceURL)
	if _, stored := c.Logins[origin]; !stored {
		return false
	}
	delete(c.Logins, origin)
	return true
}

// SignedIn lists the origins a credential is stored for, sorted.
func (c Config) SignedIn() []string {
	origins := make([]string, 0, len(c.Logins))
	for origin := range c.Logins {
		origins = append(origins, origin)
	}
	sort.Strings(origins)
	return origins
}

// migrate moves the single credential an older release stored into Logins,
// under the service it was stored with, and keeps that service the default.
// A login already stored for that service is newer and wins. It also moves
// review.ollamaModel into review.models.ollama, where a model set there
// already is newer and wins.
func (c *Config) migrate() {
	if r := c.Review; r != nil && r.LegacyOllamaModel != "" {
		if r.Models["ollama"] == "" {
			if r.Models == nil {
				r.Models = map[string]string{}
			}
			r.Models["ollama"] = r.LegacyOllamaModel
		}
		r.LegacyOllamaModel = ""
	}
	token := strings.TrimSpace(c.LegacyToken)
	c.LegacyToken = ""
	if token == "" {
		return
	}
	if c.TokenFor(c.DefaultService()) == "" {
		c.SetToken(c.DefaultService(), token)
	}
}

// Review contains local reviewer settings.
type Review struct {
	Reviewers []string `json:"reviewers,omitempty"`
	// Fallbacks stand in, in order, for reviewers that fail.
	Fallbacks []string `json:"fallbacks,omitempty"`
	Timeout   string   `json:"timeout,omitempty"`
	// MinCompleted is how many reviewers must finish for a clean review;
	// zero means review.DefaultMinCompleted.
	MinCompleted int `json:"minCompleted,omitempty"`
	// SecondPass turns on the second pass: on the first review of a large
	// change, each Codex and Claude Code reviewer is asked to look again.
	SecondPass bool               `json:"secondPass,omitempty"`
	Adapters   map[string]Adapter `json:"adapters,omitempty"`
	// Provider, when "copilot", runs the families GitHub Copilot serves
	// through Copilot CLI.
	Provider string `json:"provider,omitempty"`
	// LegacyOllamaModel is where an unreleased build kept the Ollama
	// model; migrate moves it into Models.
	LegacyOllamaModel string `json:"ollamaModel,omitempty"`
	// Models names the model of each family that does not choose its own,
	// such as "ollama" or "openrouter".
	Models map[string]string `json:"models,omitempty"`
	// DSH holds settings for the dsh adapter's default command.
	DSH *DSH `json:"dsh,omitempty"`
	// Prices are the user's own prices for what a review costs, by model
	// id, family or adapter. One applies over an adapter's own figure and
	// over the built-in list prices.
	Prices map[string]Price `json:"prices,omitempty"`
	// Billing says, by adapter, how the login pays: metered, subscription
	// or local.
	Billing map[string]string `json:"billing,omitempty"`
}

// Price is what a model costs, in US dollars: per million tokens, and per
// prompt for a plan that bills by the request. A cache price left out is the
// input price.
type Price struct {
	Input       float64  `json:"input,omitempty"`
	CachedRead  *float64 `json:"cachedRead,omitempty"`
	CachedWrite *float64 `json:"cachedWrite,omitempty"`
	Output      float64  `json:"output,omitempty"`
	Request     float64  `json:"request,omitempty"`
}

// DSH configures the default dsh command without replacing it, so its
// pinned package still follows the CLI.
type DSH struct {
	// APIKeyFile is an absolute path to a file holding the DeepSeek API key.
	APIKeyFile string `json:"apiKeyFile,omitempty"`
}

// Empty reports whether no review setting is set.
func (r *Review) Empty() bool {
	return r == nil || len(r.Reviewers) == 0 && len(r.Fallbacks) == 0 && r.Timeout == "" && r.MinCompleted == 0 && !r.SecondPass && len(r.Adapters) == 0 && r.Provider == "" && r.LegacyOllamaModel == "" && len(r.Models) == 0 && (r.DSH == nil || r.DSH.APIKeyFile == "") && len(r.Prices) == 0 && len(r.Billing) == 0
}

// DSHKeyFile is the configured DeepSeek key file, or empty.
func (r *Review) DSHKeyFile() string {
	if r == nil || r.DSH == nil {
		return ""
	}
	return r.DSH.APIKeyFile
}

// Gate controls which hosted findings block push approval.
type Gate struct {
	BlockOn string `json:"blockOn,omitempty"`
}

// Adapter overrides an ACP adapter command.
type Adapter struct {
	Command []string `json:"command"`
}

// Path returns the configuration file location.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config directory: %w", err)
	}
	return filepath.Join(dir, "slopcop", "config.json"), nil
}

// NoticePath returns the file, next to the configuration, that records when
// the last upgrade notice was printed.
func NoticePath() (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "update-notice"), nil
}

// HealthNoticePath returns the file, next to the configuration, that
// records when a check last printed each repository's code health note.
func HealthNoticePath() (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "health-notice"), nil
}

// SkillBackupDir returns the directory, next to the configuration, that
// keeps a copy of a skill with local edits before an update replaces it.
// It is outside every skills directory, so no harness loads a copy as a
// second slopcop skill.
func SkillBackupDir() (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "skill-backups"), nil
}

// Load reads the configuration. A missing file is not an error.
func Load() (Config, error) {
	var cfg Config
	path, err := Path()
	if err != nil {
		return cfg, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.migrate()
	return cfg, nil
}

// Save writes the configuration owner-only and returns the path.
func Save(cfg Config) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	cfg.migrate()
	if cfg.Review != nil && cfg.Review.Empty() {
		cfg.Review = nil
	}
	if cfg.Gate != nil && cfg.Gate.BlockOn == "" {
		cfg.Gate = nil
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, fileMode); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Chmod(path, fileMode); err != nil {
		return "", fmt.Errorf("secure %s: %w", path, err)
	}
	return path, nil
}
