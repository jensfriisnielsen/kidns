// Package oidc wraps the OpenID Connect authorization-code flow used by the web
// UI. It is a thin layer over go-oidc so the rest of the service only deals with
// an Identity (subject, username, groups) rather than tokens.
package oidc

import (
	"context"
	"fmt"
	"strings"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config is everything needed to talk to an identity provider.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	// AdminGroup is the IdP group whose members become admins. Empty means
	// "membership of this group is not required to be an admin" - i.e. nobody
	// gets admin from OIDC, which is the safe default.
	AdminGroup string
	// Scopes requested at the authorization endpoint.
	Scopes []string
}

// Identity is what we keep from a verified ID token.
type Identity struct {
	Subject  string
	Username string
	Email    string
	Groups   []string
}

// IsAdmin reports whether the identity is in the configured admin group.
func (p *Provider) IsAdmin(id Identity) bool {
	if p.cfg.AdminGroup == "" {
		return false
	}
	for _, g := range id.Groups {
		if g == p.cfg.AdminGroup {
			return true
		}
	}
	return false
}

// Provider is a discovered OIDC provider plus its OAuth2 config.
type Provider struct {
	cfg      Config
	oauth    oauth2.Config
	verifier *gooidc.IDTokenVerifier
}

// New discovers the issuer and prepares the verifier. Discovery is a network
// call, so callers should pass a bounded context; on the tailnet the IdP is a
// local service.
func New(ctx context.Context, cfg Config) (*Provider, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" {
		return nil, fmt.Errorf("oidc: issuer and client id are required")
	}
	if cfg.RedirectURL == "" {
		return nil, fmt.Errorf("oidc: redirect url is required")
	}
	scopes := resolveScopes(cfg)

	provider, err := gooidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery against %s: %w", cfg.Issuer, err)
	}
	return &Provider{
		cfg:      cfg,
		verifier: provider.Verifier(&gooidc.Config{ClientID: cfg.ClientID}),
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       scopes,
		},
	}, nil
}

// resolveScopes returns the scopes to request. An explicit list wins. Otherwise
// we ask for the standard OIDC scopes plus the groups claim ONLY when an admin
// group is configured: a `groups` scope is not a standard OIDC scope, and an IdP
// that does not define it (Keycloak does not, by default) rejects the whole
// authorization request with `invalid_scope` - so requesting it unconditionally
// breaks sign-in for every user, not just admins.
func resolveScopes(cfg Config) []string {
	if len(cfg.Scopes) > 0 {
		return cfg.Scopes
	}
	scopes := []string{gooidc.ScopeOpenID, "profile", "email"}
	if cfg.AdminGroup != "" {
		scopes = append(scopes, "groups")
	}
	return scopes
}

// AuthCodeURL is where to send the browser to start a login.
func (p *Provider) AuthCodeURL(state string) string {
	return p.oauth.AuthCodeURL(state)
}

// Exchange completes the flow: it swaps the code for tokens, verifies the ID
// token's signature/issuer/audience/nonce, and returns the identity.
func (p *Provider) Exchange(ctx context.Context, code string) (Identity, error) {
	token, err := p.oauth.Exchange(ctx, code)
	if err != nil {
		return Identity{}, fmt.Errorf("oidc: exchanging code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return Identity{}, fmt.Errorf("oidc: no id_token in the token response")
	}
	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return Identity{}, fmt.Errorf("oidc: verifying id token: %w", err)
	}

	var claims struct {
		PreferredUsername string   `json:"preferred_username"`
		Email             string   `json:"email"`
		Groups            []string `json:"groups"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("oidc: reading claims: %w", err)
	}

	username := firstNonEmpty(claims.PreferredUsername, localPart(claims.Email), idToken.Subject)
	return Identity{
		Subject:  idToken.Subject,
		Username: username,
		Email:    claims.Email,
		Groups:   claims.Groups,
	}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func localPart(email string) string {
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return ""
}
