// Package config loads the glue service's configuration from flags, environment
// variables, and a systemd LoadCredential-style secrets file.
package config

import (
	"bufio"
	"flag"
	"fmt"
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
	scheduleTick := fs.String("schedule-tick-interval", envOr("GLUE_SCHEDULE_TICK_INTERVAL", "30s"), "how often the scheduler re-evaluates state (Go duration)")
	logPoll := fs.String("log-poll-interval", envOr("GLUE_LOG_POLL_INTERVAL", "15s"), "how often the alerter polls Technitium's query log (Go duration)")
	credentialsFile := fs.String("credentials-file", envOr("GLUE_CREDENTIALS_FILE", ""), "path to a dotenv-style file containing secrets (TECHNITIUM_API_TOKEN, NTFY_AUTH_TOKEN, GLUE_SHARED_PASSWORD_HASH)")

	if err := fs.Parse(args); err != nil {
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
		CredentialsFile:           *credentialsFile,
	}

	// Secrets can also come from the environment directly (handy for local dev); the
	// credentials file, if present, takes precedence since that's the production path.
	cfg.TechnitiumAPIToken = os.Getenv("TECHNITIUM_API_TOKEN")
	cfg.NtfyAuthToken = os.Getenv("NTFY_AUTH_TOKEN")
	cfg.SharedPasswordHash = os.Getenv("GLUE_SHARED_PASSWORD_HASH")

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
