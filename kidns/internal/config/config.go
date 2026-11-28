// Package config loads the glue service's configuration from flags, environment
// variables, and a systemd LoadCredential-style secrets file.
package config

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

type Config struct {
	ListenAddress string
	Port          int
	DBPath        string

	TechnitiumBaseURL         string
	TechnitiumAPIToken        string
	TechnitiumLogAppName      string // the installed query-log app's display name
	TechnitiumLogAppClassPath string // and its .NET class path - both required by /api/logs/query
	NtfyURL                   string
	NtfyTopic                 string
	NtfyAuthToken             string
	SharedPasswordHash        string // hex sha256 of the shared household password

	ScheduleTickInterval time.Duration
	LogPollInterval      time.Duration

	// Git-mirrored state (optional; disabled when GitStateDir is empty). When
	// set, the service periodically renders the policy state to GitStateFile
	// inside this working tree and commits+pushes it on change.
	GitStateDir         string
	GitStateFile        string
	GitStateBranch      string
	GitStateRemote      string
	GitStateAuthorName  string
	GitStateAuthorEmail string
	GitSyncInterval     time.Duration

	// OpenID Connect (optional). When Issuer and ClientID are set, the web UI
	// offers SSO and user roles come from the IdP's groups; the shared password
	// stays as a break-glass admin.
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCRedirectURL  string
	OIDCAdminGroup   string

	// Defaults for a NEW user when nothing else sets them - a person created on
	// their first OIDC login, or by `kidns passwd` without an explicit flag. For
	// OIDC-provisioned users an admin group still takes precedence over
	// DefaultRole: a member is always made an admin.
	DefaultRole    string // "admin" or "user"
	DefaultProfile string // empty = none

	// TrustedProxies are the reverse proxies whose X-Forwarded-For may be
	// believed: comma-separated CIDRs, or bare addresses. Empty means "believe
	// nobody", which is right when clients reach the service directly.
	//
	// The web UI uses it to see the REAL client address. Behind Traefik (how mon
	// serves kidns.jaoa.dk) r.RemoteAddr is the proxy's own address, so without
	// this every sign-in looks like it came from the proxy and the login-time
	// device adoption mis-attributes addresses.
	TrustedProxies []string

	CredentialsFile string
}

// Load parses flags (falling back to environment variables for anything not passed on
// the command line) and then overlays secrets read from CredentialsFile, if set.
func Load(args []string) (*Config, error) {
	fs := flag.NewFlagSet("kidns", flag.ContinueOnError)

	listenAddress := fs.String("listen-address", envOr("GLUE_LISTEN_ADDRESS", "0.0.0.0"), "address to listen on")
	port := fs.Int("port", envOrInt("GLUE_PORT", 8080), "port to listen on")
	dbPath := fs.String("db", envOr("GLUE_DB_PATH", "kidns.db"), "path to the SQLite database file")
	technitiumURL := fs.String("technitium-url", envOr("GLUE_TECHNITIUM_API_URL", "http://127.0.0.1:5380"), "base URL of the Technitium DNS Server REST API")
	logAppName := fs.String("technitium-log-app-name", envOr("GLUE_TECHNITIUM_LOG_APP_NAME", "Query Logs (Sqlite)"), "display name of the installed Technitium query-log app, as required by /api/logs/query")
	logAppClassPath := fs.String("technitium-log-app-classpath", envOr("GLUE_TECHNITIUM_LOG_APP_CLASSPATH", "QueryLogsSqlite.App"), "class path of the installed Technitium query-log app, as required by /api/logs/query")
	ntfyURL := fs.String("ntfy-url", envOr("GLUE_NTFY_URL", ""), "base URL of the ntfy instance to push alerts to")
	ntfyTopic := fs.String("ntfy-topic", envOr("GLUE_NTFY_TOPIC", ""), "ntfy topic to publish alerts to")
	scheduleTick := fs.String("schedule-tick-interval", envOr("GLUE_SCHEDULE_TICK_INTERVAL", "1m"), "how often the scheduler re-evaluates state (Go duration)")
	logPoll := fs.String("log-poll-interval", envOr("GLUE_LOG_POLL_INTERVAL", "15s"), "how often the alerter polls Technitium's query log (Go duration)")
	credentialsFile := fs.String("credentials-file", envOr("GLUE_CREDENTIALS_FILE", ""), "path to a dotenv-style file containing secrets (TECHNITIUM_API_TOKEN, NTFY_AUTH_TOKEN, GLUE_SHARED_PASSWORD_HASH)")
	gitStateDir := fs.String("git-state-dir", envOr("GLUE_GIT_STATE_DIR", ""), "git working tree to mirror the policy state into (empty = disabled)")
	gitStateFile := fs.String("git-state-file", envOr("GLUE_GIT_STATE_FILE", "state.yaml"), "state file path, relative to --git-state-dir")
	gitStateBranch := fs.String("git-state-branch", envOr("GLUE_GIT_STATE_BRANCH", "main"), "branch to push the state to")
	gitStateRemote := fs.String("git-state-remote", envOr("GLUE_GIT_STATE_REMOTE", "origin"), "git remote to push the state to")
	gitAuthorName := fs.String("git-state-author-name", envOr("GLUE_GIT_STATE_AUTHOR_NAME", "kidns"), "commit author name for state commits")
	gitAuthorEmail := fs.String("git-state-author-email", envOr("GLUE_GIT_STATE_AUTHOR_EMAIL", "kidns@localhost"), "commit author email for state commits")
	gitSyncInterval := fs.String("git-state-interval", envOr("GLUE_GIT_STATE_INTERVAL", "10s"), "how often the state is checked for changes (Go duration)")
	oidcIssuer := fs.String("oidc-issuer", envOr("GLUE_OIDC_ISSUER", ""), "OIDC issuer URL (empty = SSO disabled)")
	oidcClientID := fs.String("oidc-client-id", envOr("GLUE_OIDC_CLIENT_ID", ""), "OIDC client id")
	oidcRedirectURL := fs.String("oidc-redirect-url", envOr("GLUE_OIDC_REDIRECT_URL", ""), "OIDC redirect URL, e.g. https://host/auth/callback")
	oidcAdminGroup := fs.String("oidc-admin-group", envOr("GLUE_OIDC_ADMIN_GROUP", ""), "IdP group whose members are admins (empty = nobody is admin via OIDC)")
	defaultRole := fs.String("default-role", envOr("GLUE_DEFAULT_ROLE", "user"), "role for a NEW user (admin or user); an OIDC admin group still wins")
	defaultProfile := fs.String("default-profile", envOr("GLUE_DEFAULT_PROFILE", envOr("GLUE_OIDC_DEFAULT_PROFILE", "")), "profile for a NEW user (empty = none; exact profile name)")
	trustedProxies := fs.String("trusted-proxies", envOr("GLUE_TRUSTED_PROXIES", ""), "comma-separated CIDRs (or addresses) of reverse proxies whose X-Forwarded-For may be believed (empty = trust nobody)")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	if *defaultRole != "admin" && *defaultRole != "user" {
		return nil, fmt.Errorf("--default-role must be \"admin\" or \"user\", got %q", *defaultRole)
	}

	proxies, err := splitProxies(*trustedProxies)
	if err != nil {
		return nil, err
	}

	scheduleTickDur, err := time.ParseDuration(*scheduleTick)
	if err != nil {
		return nil, fmt.Errorf("invalid --schedule-tick-interval %q: %w", *scheduleTick, err)
	}
	logPollDur, err := time.ParseDuration(*logPoll)
	if err != nil {
		return nil, fmt.Errorf("invalid --log-poll-interval %q: %w", *logPoll, err)
	}
	gitSyncDur, err := time.ParseDuration(*gitSyncInterval)
	if err != nil {
		return nil, fmt.Errorf("invalid --git-state-interval %q: %w", *gitSyncInterval, err)
	}

	cfg := &Config{
		ListenAddress:             *listenAddress,
		Port:                      *port,
		DBPath:                    *dbPath,
		TechnitiumBaseURL:         *technitiumURL,
		TechnitiumLogAppName:      *logAppName,
		TechnitiumLogAppClassPath: *logAppClassPath,
		NtfyURL:                   *ntfyURL,
		NtfyTopic:                 *ntfyTopic,
		ScheduleTickInterval:      scheduleTickDur,
		LogPollInterval:           logPollDur,
		GitStateDir:               *gitStateDir,
		GitStateFile:              *gitStateFile,
		GitStateBranch:            *gitStateBranch,
		GitStateRemote:            *gitStateRemote,
		GitStateAuthorName:        *gitAuthorName,
		GitStateAuthorEmail:       *gitAuthorEmail,
		GitSyncInterval:           gitSyncDur,
		OIDCIssuer:                *oidcIssuer,
		OIDCClientID:              *oidcClientID,
		OIDCRedirectURL:           *oidcRedirectURL,
		OIDCAdminGroup:            *oidcAdminGroup,
		DefaultRole:               *defaultRole,
		DefaultProfile:            *defaultProfile,
		TrustedProxies:            proxies,
		CredentialsFile:           *credentialsFile,
	}

	// Secrets can also come from the environment directly (handy for local dev); the
	// credentials file, if present, takes precedence since that's the production path.
	cfg.TechnitiumAPIToken = os.Getenv("TECHNITIUM_API_TOKEN")
	cfg.NtfyAuthToken = os.Getenv("NTFY_AUTH_TOKEN")
	cfg.SharedPasswordHash = os.Getenv("GLUE_SHARED_PASSWORD_HASH")
	cfg.OIDCClientSecret = os.Getenv("OIDC_CLIENT_SECRET")

	if cfg.CredentialsFile != "" {
		secrets, err := loadDotenv(cfg.CredentialsFile)
		if err != nil {
			return nil, fmt.Errorf("reading credentials file %q: %w", cfg.CredentialsFile, err)
		}
		if v, ok := secrets["TECHNITIUM_API_TOKEN"]; ok {
			cfg.TechnitiumAPIToken = v
		}
		if v, ok := secrets["NTFY_AUTH_TOKEN"]; ok {
			cfg.NtfyAuthToken = v
		}
		if v, ok := secrets["GLUE_SHARED_PASSWORD_HASH"]; ok {
			cfg.SharedPasswordHash = v
		}
		if v, ok := secrets["OIDC_CLIENT_SECRET"]; ok {
			cfg.OIDCClientSecret = v
		}
	}

	// The OIDC client secret, most-explicit last. The legacy env/credentials paths
	// above stay for compatibility; the two GLUE_OIDC_* knobs win over them, and
	// the PATH form (a file) wins over the literal. The file form keeps the secret
	// out of the process environment entirely, which is why it takes precedence.
	if v := os.Getenv("GLUE_OIDC_CLIENT_SECRET"); v != "" {
		cfg.OIDCClientSecret = v
	}
	if p := os.Getenv("GLUE_OIDC_CLIENT_SECRET_PATH"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("reading GLUE_OIDC_CLIENT_SECRET_PATH %q: %w", p, err)
		}
		cfg.OIDCClientSecret = strings.TrimSpace(string(b))
	}

	if cfg.TechnitiumAPIToken == "" {
		return nil, fmt.Errorf("no Technitium API token configured (set TECHNITIUM_API_TOKEN or put it in --credentials-file)")
	}
	if cfg.SharedPasswordHash == "" {
		return nil, fmt.Errorf("no shared password hash configured (set GLUE_SHARED_PASSWORD_HASH or put it in --credentials-file)")
	}
	if cfg.NtfyURL == "" || cfg.NtfyTopic == "" {
		return nil, fmt.Errorf("--ntfy-url and --ntfy-topic (or GLUE_NTFY_URL/GLUE_NTFY_TOPIC) must both be set")
	}

	return cfg, nil
}

// splitProxies parses the comma-separated trusted-proxy list. Each entry must be
// a CIDR or a bare address (read as a single host); a bad entry fails startup
// rather than silently trusting nothing - or everything.
func splitProxies(spec string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(part); err != nil && net.ParseIP(part) == nil {
			return nil, fmt.Errorf("--trusted-proxies entry %q is neither an address nor a CIDR", part)
		}
		out = append(out, part)
	}
	return out, nil
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func envOrInt(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return def
	}
	return n
}

// loadDotenv parses a simple KEY=VALUE file, one assignment per line, ignoring blank
// lines and lines starting with '#'. No quoting/escaping support - this is deliberately
// minimal for a secrets file we control the format of ourselves.
func loadDotenv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		out[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
