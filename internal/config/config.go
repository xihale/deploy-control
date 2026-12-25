// Package config loads and validates deployd's YAML configuration.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Role is the authorization role of an API user.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleViewer Role = "viewer"
)

// User is an API user with a pre-hashed bearer token.
type User struct {
	Name      string `yaml:"name"`
	TokenHash string `yaml:"token_hash"` // hex-encoded SHA-256 of the bearer token
	Role      Role   `yaml:"role"`
}

// Site is a deployable site bound to one git repo, branch and script.
type Site struct {
	Name             string   `yaml:"name"`
	Repo             string   `yaml:"repo"`
	Branch           string   `yaml:"branch"`
	URL              string   `yaml:"url"`
	RefRegex         string   `yaml:"ref_regex"` // optional regex matching full webhook ref (e.g. ^refs/tags/web-v[0-9]+\.[0-9]+\.[0-9]+$)
	Events           []string `yaml:"events"`       // optional GitHub webhook events (push, release); empty defaults to ["push"]
	WatchPaths       []string `yaml:"watch_paths"`  // optional path prefixes; pushes without matching changes are ignored
	DebounceSec      int      `yaml:"debounce_sec"` // optional trailing-edge debounce window in seconds for push events
	Script           string   `yaml:"script"`
	WebhookSecret    string   `yaml:"webhook_secret"`
	RunAs            string   `yaml:"run_as"`        // optional unix user for CI isolation; empty = current user
	Hosts            []string `yaml:"hosts"`         // optional extra hostnames mapped to this site for analytics
	TelemetryDir     string   `yaml:"telemetry_dir"` // optional directory written by goke-telemetry (daily/*.json & errors/*.json)
	compiledRefRegex *regexp.Regexp
}

// Fetch holds the unified fetch policy. HTTPS remotes try the proxy first
// (attempts 1-4) and fall back to direct on the final attempt; SSH remotes stay direct.
type Fetch struct {
	Proxy string `yaml:"proxy"`
}

// Shield configures honeypot detection, auto-banning, and Caddy ban-list syncing.
type Shield struct {
	Enabled           bool     `yaml:"enabled"`
	BanTTLHours       int      `yaml:"ban_ttl_hours"`       // <=0 defaults to 168 (7 days)
	MaxBans           int      `yaml:"max_bans"`            // <=0 defaults to 5000 active entries (LRU evicts oldest auto-bans)
	SubnetThreshold   int      `yaml:"subnet_threshold"`    // <=0 defaults to 5 IPs per /24 or /64 to collapse into a CIDR ban
	ReloadCooldownSec int      `yaml:"reload_cooldown_sec"` // <=0 defaults to 15s cooldown between auto-ban Caddy reloads
	CaddyBanFile      string   `yaml:"caddy_ban_file"`      // generated Caddy snippet path (e.g. /etc/caddy/bans.caddy)
	CaddyReloadCmd    []string `yaml:"caddy_reload_cmd"`    // optional command executed after CaddyBanFile updates
	AllowIPs          []string `yaml:"allow_ips"`           // extra IPs/CIDRs exempt from auto-ban
	HoneypotPaths     []string `yaml:"honeypot_paths"`      // optional extra honeypot paths/prefixes
	ExcludePHPSites   []string `yaml:"exclude_php_sites"`   // sites where *.php is legitimate (e.g. fresh)
	BanScanners       *bool    `yaml:"ban_scanners"`        // nil defaults to true
	resolvedBanFile   string
}

// Analytics configures passive Caddy JSON access-log ingestion and web traffic reporting.
type Analytics struct {
	Enabled       bool     `yaml:"enabled"`
	DBPath        string   `yaml:"db_path"`
	CaddyLogs     []string `yaml:"caddy_logs"`
	Timezone      string   `yaml:"timezone"`       // IANA timezone for daily/hourly bucketing; empty = UTC
	RetentionDays int      `yaml:"retention_days"` // days to retain daily stats/visitors; <=0 defaults to 365
	IgnoreBots    *bool    `yaml:"ignore_bots"`    // nil defaults to true
	ExcludePaths  []string `yaml:"exclude_paths"`
	ExcludeIPs    []string `yaml:"exclude_ips"`
	Shield        Shield   `yaml:"shield"`
	resolvedDB    string
	resolvedLogs  []string
	location      *time.Location
}

// Config is the top-level deployd configuration.
type Config struct {
	Listen             string    `yaml:"listen"`
	DBPath             string    `yaml:"db_path"`
	StateDir           string    `yaml:"state_dir"`
	GlobalConcurrency  int       `yaml:"global_concurrency"`
	DeployTimeoutSec   int       `yaml:"deploy_timeout_sec"`
	LogDir             string    `yaml:"log_dir"`
	WebDir             string    `yaml:"web_dir"` // static frontend export; empty = API only
	Fetch              Fetch     `yaml:"fetch"`
	Analytics          Analytics `yaml:"analytics"`
	Users              []User    `yaml:"users"`
	Sites              []Site    `yaml:"sites"`
	listenHost         string
	listenPort         string
	resolvedDBPath     string
	resolvedStateDir   string
	resolvedLogDir     string
	resolvedWebDir     string
	resolvedScriptPath map[string]string
}

var (
	nameRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	branchRe    = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	shaRe       = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
	tokenHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	userRe      = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// Load reads, parses and validates the YAML config at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var c Config
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := c.validate(path); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) validate(cfgPath string) error {
	base := cfgDir(cfgPath)

	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("config: listen %q: %w", c.Listen, err)
	}
	if port == "" || !validPort(port) {
		return fmt.Errorf("config: listen %q: invalid port", c.Listen)
	}
	c.listenHost, c.listenPort = host, port

	if c.GlobalConcurrency <= 0 {
		c.GlobalConcurrency = 2
	}
	if c.GlobalConcurrency > 32 {
		return fmt.Errorf("config: global_concurrency %d exceeds cap 32", c.GlobalConcurrency)
	}
	if c.DeployTimeoutSec <= 0 {
		c.DeployTimeoutSec = 1800
	}

	c.resolvedDBPath = c.resolve(base, c.DBPath, filepath.Join(base, "deploy.db"))
	c.resolvedStateDir = c.resolve(base, c.StateDir, filepath.Join(base, "state"))
	c.resolvedLogDir = c.resolve(base, c.LogDir, filepath.Join(c.resolvedStateDir, "logs"))
	c.resolvedWebDir = c.resolve(base, c.WebDir, "")

	// fetch.proxy: empty defaults to the unified snirect endpoint; "none" disables proxying entirely.
	trimmedProxy := strings.TrimSpace(c.Fetch.Proxy)
	if trimmedProxy == "" {
		c.Fetch.Proxy = "http://127.0.0.1:7654"
	} else if strings.EqualFold(trimmedProxy, "none") {
		c.Fetch.Proxy = ""
	}

	if len(c.Users) == 0 {
		return fmt.Errorf("config: at least one user is required")
	}
	seenUsers := map[string]bool{}
	for i := range c.Users {
		u := &c.Users[i]
		u.Name = strings.TrimSpace(u.Name)
		u.TokenHash = strings.ToLower(strings.TrimSpace(u.TokenHash))
		u.Role = Role(strings.ToLower(strings.TrimSpace(string(u.Role))))
		if !nameRe.MatchString(u.Name) {
			return fmt.Errorf("config: users[%d] invalid name %q", i, u.Name)
		}
		if seenUsers[u.Name] {
			return fmt.Errorf("config: duplicate user %q", u.Name)
		}
		seenUsers[u.Name] = true
		if !tokenHashRe.MatchString(u.TokenHash) {
			return fmt.Errorf("config: user %q token_hash must be 64 lowercase hex chars (sha256)", u.Name)
		}
		switch u.Role {
		case RoleAdmin, RoleViewer:
		default:
			return fmt.Errorf("config: user %q role must be admin or viewer, got %q", u.Name, u.Role)
		}
	}

	if len(c.Sites) == 0 {
		return fmt.Errorf("config: at least one site is required")
	}
	c.resolvedScriptPath = map[string]string{}
	seenSites := map[string]bool{}
	for i := range c.Sites {
		s := &c.Sites[i]
		s.Name = strings.TrimSpace(s.Name)
		s.Repo = strings.TrimSpace(s.Repo)
		s.Branch = strings.TrimSpace(s.Branch)
		s.URL = strings.TrimSpace(s.URL)
		s.RefRegex = strings.TrimSpace(s.RefRegex)
		s.Script = strings.TrimSpace(s.Script)
		s.RunAs = strings.TrimSpace(s.RunAs)
		if !nameRe.MatchString(s.Name) {
			return fmt.Errorf("config: sites[%d] invalid name %q", i, s.Name)
		}
		if seenSites[s.Name] {
			return fmt.Errorf("config: duplicate site %q", s.Name)
		}
		seenSites[s.Name] = true
		if s.Repo == "" {
			return fmt.Errorf("config: site %q repo is required", s.Name)
		}
		if !ValidBranch(s.Branch) {
			return fmt.Errorf("config: site %q invalid branch %q", s.Name, s.Branch)
		}
		if s.URL != "" {
			u, err := url.Parse(s.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("config: site %q invalid url %q", s.Name, s.URL)
			}
		}
		if s.RefRegex != "" {
			re, err := regexp.Compile(s.RefRegex)
			if err != nil {
				return fmt.Errorf("config: site %q invalid ref_regex %q: %w", s.Name, s.RefRegex, err)
			}
			s.compiledRefRegex = re
		}
		if len(s.Events) > 0 {
			seenEvents := map[string]bool{}
			normalized := make([]string, 0, len(s.Events))
			for _, raw := range s.Events {
				ev := strings.ToLower(strings.TrimSpace(raw))
				switch ev {
				case "push", "release":
				default:
					return fmt.Errorf("config: site %q unsupported webhook event %q (want push or release)", s.Name, raw)
				}
				if seenEvents[ev] {
					return fmt.Errorf("config: site %q duplicate webhook event %q", s.Name, ev)
				}
				seenEvents[ev] = true
				normalized = append(normalized, ev)
			}
			s.Events = normalized
		}
		if s.DebounceSec < 0 {
			return fmt.Errorf("config: site %q debounce_sec must be >= 0", s.Name)
		}
		if len(s.WatchPaths) > 0 {
			cleanPaths := make([]string, 0, len(s.WatchPaths))
			for _, raw := range s.WatchPaths {
				p := strings.TrimSpace(raw)
				p = strings.TrimPrefix(p, "./")
				p = strings.TrimLeft(p, "/")
				if p != "" && !slices.Contains(cleanPaths, p) {
					cleanPaths = append(cleanPaths, p)
				}
			}
			s.WatchPaths = cleanPaths
		}
		if !filepath.IsAbs(s.Script) {
			return fmt.Errorf("config: site %q script %q must be an absolute path", s.Name, s.Script)
		}
		if s.RunAs != "" && !userRe.MatchString(s.RunAs) {
			return fmt.Errorf("config: site %q invalid run_as user %q", s.Name, s.RunAs)
		}
		resolved := filepath.Clean(s.Script)
		if resolved != s.Script {
			return fmt.Errorf("config: site %q script %q must be a clean absolute path", s.Name, s.Script)
		}
		c.resolvedScriptPath[s.Name] = resolved
		if len(s.Hosts) > 0 {
			cleanHosts := make([]string, 0, len(s.Hosts))
			for _, h := range s.Hosts {
				h = normalizeHost(h)
				if h != "" && !slices.Contains(cleanHosts, h) {
					cleanHosts = append(cleanHosts, h)
				}
			}
			s.Hosts = cleanHosts
		}
		if strings.TrimSpace(s.TelemetryDir) != "" {
			s.TelemetryDir = c.resolve(base, s.TelemetryDir, "")
		}
	}

	if err := c.validateAnalytics(base); err != nil {
		return err
	}
	return nil
}

func (c *Config) validateAnalytics(base string) error {
	a := &c.Analytics
	a.resolvedDB = c.resolve(base, a.DBPath, filepath.Join(filepath.Dir(c.resolvedDBPath), "analytics.db"))
	tz := strings.TrimSpace(a.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("config: analytics.timezone %q: %w", tz, err)
	}
	a.Timezone = tz
	a.location = loc

	if a.RetentionDays < 0 {
		return fmt.Errorf("config: analytics.retention_days must be >= 0")
	}
	if a.RetentionDays == 0 {
		a.RetentionDays = 365
	}

	a.resolvedLogs = make([]string, 0, len(a.CaddyLogs))
	for _, p := range a.CaddyLogs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		a.resolvedLogs = append(a.resolvedLogs, c.resolve(base, p, ""))
	}

	cleanPaths := make([]string, 0, len(a.ExcludePaths))
	for _, p := range a.ExcludePaths {
		p = strings.TrimSpace(p)
		if p != "" {
			cleanPaths = append(cleanPaths, p)
		}
	}
	a.ExcludePaths = cleanPaths

	cleanIPs := make([]string, 0, len(a.ExcludeIPs))
	for _, raw := range a.ExcludeIPs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, err := netip.ParsePrefix(raw); err != nil {
			if _, err2 := netip.ParseAddr(raw); err2 != nil {
				return fmt.Errorf("config: analytics.exclude_ips invalid IP/CIDR %q", raw)
			}
		}
		cleanIPs = append(cleanIPs, raw)
	}
	a.ExcludeIPs = cleanIPs

	sh := &a.Shield
	if sh.BanTTLHours < 0 {
		return fmt.Errorf("config: analytics.shield.ban_ttl_hours must be >= 0")
	}
	if sh.BanTTLHours == 0 {
		sh.BanTTLHours = 168
	}
	if sh.MaxBans < 0 {
		return fmt.Errorf("config: analytics.shield.max_bans must be >= 0")
	}
	if sh.MaxBans == 0 {
		sh.MaxBans = 5000
	}
	if sh.SubnetThreshold < 0 {
		return fmt.Errorf("config: analytics.shield.subnet_threshold must be >= 0")
	}
	if sh.SubnetThreshold == 0 {
		sh.SubnetThreshold = 5
	}
	if sh.ReloadCooldownSec < 0 {
		return fmt.Errorf("config: analytics.shield.reload_cooldown_sec must be >= 0")
	}
	if sh.ReloadCooldownSec == 0 {
		sh.ReloadCooldownSec = 15
	}
	if strings.TrimSpace(sh.CaddyBanFile) != "" {
		sh.resolvedBanFile = c.resolve(base, sh.CaddyBanFile, "")
	}
	cleanAllow := make([]string, 0, len(sh.AllowIPs))
	for _, raw := range sh.AllowIPs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, err := netip.ParsePrefix(raw); err != nil {
			if _, err2 := netip.ParseAddr(raw); err2 != nil {
				return fmt.Errorf("config: analytics.shield.allow_ips invalid IP/CIDR %q", raw)
			}
		}
		cleanAllow = append(cleanAllow, raw)
	}
	sh.AllowIPs = cleanAllow

	cleanHoneypot := make([]string, 0, len(sh.HoneypotPaths))
	for _, p := range sh.HoneypotPaths {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			cleanHoneypot = append(cleanHoneypot, p)
		}
	}
	sh.HoneypotPaths = cleanHoneypot

	cleanExPHP := make([]string, 0, len(sh.ExcludePHPSites))
	for _, s := range sh.ExcludePHPSites {
		s = strings.TrimSpace(s)
		if s != "" {
			cleanExPHP = append(cleanExPHP, s)
		}
	}
	sh.ExcludePHPSites = cleanExPHP

	cleanCmd := make([]string, 0, len(sh.CaddyReloadCmd))
	for _, arg := range sh.CaddyReloadCmd {
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			cleanCmd = append(cleanCmd, trimmed)
		}
	}
	sh.CaddyReloadCmd = cleanCmd
	return nil
}

// resolve returns an absolute path: v if already absolute, else v joined onto
// base (the config file's directory). Empty v falls back to def.
func (c *Config) resolve(base, v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	if filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return filepath.Clean(filepath.Join(base, v))
}

func cfgDir(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "."
	}
	return filepath.Dir(abs)
}

func validPort(p string) bool {
	n := 0
	for _, r := range p {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	if len(p) > 5 || n < 1 || n > 65535 {
		return false
	}
	return true
}

// ListenAddr returns the host:port to bind.
func (c *Config) ListenAddr() string { return net.JoinHostPort(c.listenHost, c.listenPort) }

// DBFile returns the resolved SQLite database path.
func (c *Config) DBFile() string { return c.resolvedDBPath }

// WorkRoot returns the root directory holding per-site worktrees.
func (c *Config) WorkRoot() string { return filepath.Join(c.resolvedStateDir, "work") }

// LogDirectory returns the resolved job-log directory.
func (c *Config) LogDirectory() string { return c.resolvedLogDir }

// WebRoot returns the resolved directory of the static frontend export, or
// "" when the service should serve the API only.
func (c *Config) WebRoot() string { return c.resolvedWebDir }

// ScriptPath returns the validated absolute script path for site.
func (c *Config) ScriptPath(site string) (string, bool) {
	p, ok := c.resolvedScriptPath[site]
	return p, ok
}

// SiteByName returns the site with the given name.
func (c *Config) SiteByName(name string) (Site, bool) {
	for _, s := range c.Sites {
		if s.Name == name {
			return s, true
		}
	}
	return Site{}, false
}

// SiteTelemetryDir returns the resolved telemetry_dir for site, or "" if unconfigured.
func (c *Config) SiteTelemetryDir(name string) string {
	s, ok := c.SiteByName(name)
	if !ok {
		return ""
	}
	return s.TelemetryDir
}

// ValidSHA reports whether s is a plausible git object name (40/64-hex).
func ValidSHA(s string) bool { return shaRe.MatchString(s) }

// ValidBranch reports whether s is a safe branch name for CLI use.
func ValidBranch(s string) bool {
	return branchRe.MatchString(s) && !strings.HasPrefix(s, "-") && !strings.HasPrefix(s, "/") && !strings.HasSuffix(s, "/") && !strings.HasSuffix(s, ".") && !strings.Contains(s, "..") && !strings.Contains(s, "//") && !strings.Contains(s, "@{")
}

// RefPattern returns the compiled webhook ref regex when configured, or nil
// for default branch matching.
func (s Site) RefPattern() (*regexp.Regexp, error) {
	if s.compiledRefRegex != nil {
		return s.compiledRefRegex, nil
	}
	if s.RefRegex == "" {
		return nil, nil
	}
	return regexp.Compile(s.RefRegex)
}

// AllowsEvent reports whether event (GitHub X-GitHub-Event) is enabled for s.
// Sites without explicit events config default to accepting push only.
func (s Site) AllowsEvent(event string) bool {
	ev := strings.ToLower(strings.TrimSpace(event))
	if len(s.Events) == 0 {
		return ev == "push"
	}
	return slices.Contains(s.Events, ev)
}

// AnalyticsHosts returns deduplicated lowercase hostnames (without port)
// derived from Site.URL and Site.Hosts for analytics log matching.
func (s Site) AnalyticsHosts() []string {
	var out []string
	if s.URL != "" {
		if u, err := url.Parse(s.URL); err == nil {
			if h := normalizeHost(u.Host); h != "" {
				out = append(out, h)
			}
		}
	}
	for _, h := range s.Hosts {
		if nh := normalizeHost(h); nh != "" && !slices.Contains(out, nh) {
			out = append(out, nh)
		}
	}
	return out
}

func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(h, ".")
}

// AnalyticsDBFile returns the resolved analytics SQLite database path.
func (c *Config) AnalyticsDBFile() string { return c.Analytics.resolvedDB }

// AnalyticsLogPaths returns resolved Caddy access log paths/globs.
func (c *Config) AnalyticsLogPaths() []string { return c.Analytics.resolvedLogs }

// AnalyticsLocation returns the configured time.Location (defaults to UTC).
func (c *Config) AnalyticsLocation() *time.Location {
	if c.Analytics.location != nil {
		return c.Analytics.location
	}
	return time.UTC
}

// ShouldIgnoreBots reports whether known crawler/bot user agents are excluded from PV/DAU.
func (a Analytics) ShouldIgnoreBots() bool {
	if a.IgnoreBots == nil {
		return true
	}
	return *a.IgnoreBots
}

// ShieldBanFile returns the resolved Caddy ban snippet file path, or "".
func (c *Config) ShieldBanFile() string { return c.Analytics.Shield.resolvedBanFile }

// ShieldBanTTL returns the default ban duration (defaults to 7 days).
func (c *Config) ShieldBanTTL() time.Duration {
	hrs := c.Analytics.Shield.BanTTLHours
	if hrs <= 0 {
		hrs = 168
	}
	return time.Duration(hrs) * time.Hour
}

// ShieldMaxBans returns the maximum number of active ban rows retained (defaults to 5000).
func (c *Config) ShieldMaxBans() int {
	if c.Analytics.Shield.MaxBans <= 0 {
		return 5000
	}
	return c.Analytics.Shield.MaxBans
}

// ShieldSubnetThreshold returns how many distinct banned IPs in one /24 or /64
// collapse into a CIDR ban (defaults to 5).
func (c *Config) ShieldSubnetThreshold() int {
	if c.Analytics.Shield.SubnetThreshold <= 0 {
		return 5
	}
	return c.Analytics.Shield.SubnetThreshold
}

// ShieldReloadCooldown returns the minimum interval between automatic Caddy
// reload invocations (defaults to 15s).
func (c *Config) ShieldReloadCooldown() time.Duration {
	sec := c.Analytics.Shield.ReloadCooldownSec
	if sec <= 0 {
		sec = 15
	}
	return time.Duration(sec) * time.Second
}

// ShouldBanScanners reports whether scanner UAs trigger auto-ban when Shield is enabled.
func (s Shield) ShouldBanScanners() bool {
	if s.BanScanners == nil {
		return true
	}
	return *s.BanScanners
}
