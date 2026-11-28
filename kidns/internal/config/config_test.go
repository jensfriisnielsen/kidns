package config

import (
	"os"
	"path/filepath"
	"testing"
)

// baseEnv sets the values Load requires, and clears the OIDC-secret knobs so each
// case is deterministic regardless of the surrounding environment.
func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TECHNITIUM_API_TOKEN", "tok")
	t.Setenv("GLUE_SHARED_PASSWORD_HASH", "hash")
	t.Setenv("GLUE_NTFY_URL", "https://ntfy.example")
	t.Setenv("GLUE_NTFY_TOPIC", "kidns")
	t.Setenv("OIDC_CLIENT_SECRET", "")
	t.Setenv("GLUE_OIDC_CLIENT_SECRET", "")
	t.Setenv("GLUE_OIDC_CLIENT_SECRET_PATH", "")
	// The Tailscale knobs are optional; clear any inherited value so the default
	// cases below are deterministic.
	os.Unsetenv("GLUE_TAILSCALE_API_TOKEN")
	os.Unsetenv("GLUE_TAILSCALE_API_TOKEN_PATH")
	os.Unsetenv("GLUE_TAILSCALE_TAILNET")
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestOIDCSecretFromCredentialsFile(t *testing.T) {
	baseEnv(t)
	creds := filepath.Join(t.TempDir(), "creds.env")
	writeFile(t, creds, "OIDC_CLIENT_SECRET=from-file\n")

	cfg, err := Load([]string{"--credentials-file", creds})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.OIDCClientSecret != "from-file" {
		t.Fatalf("secret = %q, want from-file", cfg.OIDCClientSecret)
	}
}

func TestOIDCSecretLiteralEnvBeatsCredentialsFile(t *testing.T) {
	baseEnv(t)
	creds := filepath.Join(t.TempDir(), "creds.env")
	writeFile(t, creds, "OIDC_CLIENT_SECRET=from-file\n")
	t.Setenv("GLUE_OIDC_CLIENT_SECRET", "from-env")

	cfg, err := Load([]string{"--credentials-file", creds})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.OIDCClientSecret != "from-env" {
		t.Fatalf("secret = %q, want from-env", cfg.OIDCClientSecret)
	}
}

// The file form is the production path (it keeps the secret out of the process
// environment), so it wins over the literal env var.
func TestOIDCSecretPathBeatsLiteralEnv(t *testing.T) {
	baseEnv(t)
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, secret, "from-path\n")
	t.Setenv("GLUE_OIDC_CLIENT_SECRET", "from-env")
	t.Setenv("GLUE_OIDC_CLIENT_SECRET_PATH", secret)

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.OIDCClientSecret != "from-path" {
		t.Fatalf("secret = %q, want from-path (trailing newline trimmed)", cfg.OIDCClientSecret)
	}
}

func TestOIDCSecretPathUnreadableIsFatal(t *testing.T) {
	baseEnv(t)
	t.Setenv("GLUE_OIDC_CLIENT_SECRET_PATH", filepath.Join(t.TempDir(), "does-not-exist"))

	if _, err := Load(nil); err == nil {
		t.Fatal("expected an error for an unreadable GLUE_OIDC_CLIENT_SECRET_PATH")
	}
}

// The Tailscale read token is optional: unset means "disabled" (empty token) and
// the tailnet defaults to "-" (the token's own tailnet).
func TestTailscaleKnobsReadFromEnvAndDefault(t *testing.T) {
	baseEnv(t)
	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.TailscaleAPIToken != "" {
		t.Fatalf("token = %q, want empty by default", cfg.TailscaleAPIToken)
	}
	if cfg.TailscaleTailnet != "-" {
		t.Fatalf("tailnet = %q, want \"-\" by default", cfg.TailscaleTailnet)
	}

	t.Setenv("GLUE_TAILSCALE_API_TOKEN", "ts-tok")
	t.Setenv("GLUE_TAILSCALE_TAILNET", "example.ts.net")
	cfg, err = Load(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.TailscaleAPIToken != "ts-tok" {
		t.Fatalf("token = %q, want ts-tok", cfg.TailscaleAPIToken)
	}
	if cfg.TailscaleTailnet != "example.ts.net" {
		t.Fatalf("tailnet = %q, want example.ts.net", cfg.TailscaleTailnet)
	}
}

// The file form (systemd LoadCredential) is the production path and wins over a
// literal on the environment, so the token can stay off the process environment.
func TestTailscaleTokenPathBeatsLiteralEnv(t *testing.T) {
	baseEnv(t)
	secret := filepath.Join(t.TempDir(), "tailscale-token")
	writeFile(t, secret, "tok-from-file\n")
	t.Setenv("GLUE_TAILSCALE_API_TOKEN", "tok-from-env")
	t.Setenv("GLUE_TAILSCALE_API_TOKEN_PATH", secret)

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.TailscaleAPIToken != "tok-from-file" {
		t.Fatalf("token = %q, want tok-from-file (trailing newline trimmed)", cfg.TailscaleAPIToken)
	}
}
