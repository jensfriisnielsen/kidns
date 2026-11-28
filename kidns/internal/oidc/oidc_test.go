package oidc

import (
	"testing"
)

func TestResolveScopes(t *testing.T) {
	cases := []struct {
		name       string
		cfg        Config
		want       []string
		wantGroups bool
	}{
		{
			name: "default without admin group omits groups",
			cfg:  Config{},
			want: []string{"openid", "profile", "email"},
		},
		{
			name: "admin group adds the groups scope",
			cfg:  Config{AdminGroup: "kidns-admin"},
			want: []string{"openid", "profile", "email", "groups"},
		},
		{
			name: "explicit scopes win",
			cfg:  Config{AdminGroup: "kidns-admin", Scopes: []string{"openid", "email"}},
			want: []string{"openid", "email"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveScopes(tc.cfg)
			if len(got) != len(tc.want) {
				t.Fatalf("resolveScopes = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("resolveScopes = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A `groups` scope must never be requested unless an admin group needs it: an IdP
// without a `groups` client scope rejects the whole authorization request with
// invalid_scope, which breaks sign-in entirely.
func TestResolveScopesNeverRequestsGroupsByDefault(t *testing.T) {
	for _, s := range resolveScopes(Config{}) {
		if s == "groups" {
			t.Fatal("default scopes must not include \"groups\"")
		}
	}
}
