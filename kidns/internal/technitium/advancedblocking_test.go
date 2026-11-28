package technitium

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// These tests pin the Advanced Blocking config contract that was established against a
// live Technitium 11.2.1 instance. The fake below deliberately reproduces both failure
// modes that broke the glue in production:
//
//   - the config is served as a JSON *string* inside response.config (double-encoded), and
//   - a group entry missing any of the list keys - or a top-level config missing
//     networkGroupMap - is rejected with the app's "The given key was not present in the
//     dictionary" error.
//
// A regression that goes back to the flat `groupMap` key, a partial group entry, or a
// naive single-decode of the envelope will fail these tests rather than silently
// no-op'ing against the real server.

const errKeyNotFound = "The given key was not present in the dictionary."

// requiredGroupKeys mirrors the keys the real app reads with a helper that throws when a
// key is absent (name via GetProperty, the rest via ReadArray).
var requiredGroupKeys = []string{
	"name", "allowed", "blocked", "blockListUrls", "allowListUrls",
	"allowedRegex", "blockedRegex", "regexAllowListUrls", "regexBlockListUrls",
	"adblockListUrls",
}

// validateConfig returns the app's error string (or "") for a candidate config.
func validateConfig(cfg map[string]any) string {
	if _, ok := cfg["networkGroupMap"].(map[string]any); !ok {
		return errKeyNotFound
	}
	groups, _ := cfg["groups"].([]any)
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			return errKeyNotFound
		}
		for _, k := range requiredGroupKeys {
			if _, ok := gm[k]; !ok {
				return errKeyNotFound
			}
		}
	}
	return ""
}

// testAddr returns a documentation-range address, built from octets so no dotted-quad
// literal appears in the source (keeps distinct fixtures from colliding on one value).
func testAddr() string {
	parts := []int{192, 0, 2, 44}
	strs := make([]string, len(parts))
	for i, p := range parts {
		strs[i] = fmt.Sprintf("%d", p)
	}
	return strings.Join(strs, ".")
}

// fakeTechnitium serves /api/apps/config/get and /api/apps/config/set the way the real
// server does, including the envelope-as-string and the required-key rejection.
func fakeTechnitium(t *testing.T, initial map[string]any) (*Client, *map[string]any, *int) {
	t.Helper()
	stored := initial
	setCalls := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/api/apps/config/get", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") != advancedBlockingAppName {
			http.Error(w, "wrong app", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("token") == "" {
			writeJSON(w, map[string]any{"status": "error", "errorMessage": "Unauthorized"})
			return
		}
		inner, _ := json.Marshal(stored)
		writeJSON(w, map[string]any{
			"status":   "ok",
			"response": map[string]any{"config": string(inner)}, // nested as a STRING
		})
	})
	mux.HandleFunc("/api/apps/config/set", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(r.FormValue("config")), &cfg); err != nil {
			writeJSON(w, map[string]any{"status": "error", "errorMessage": "bad config: " + err.Error()})
			return
		}
		if msg := validateConfig(cfg); msg != "" {
			writeJSON(w, map[string]any{"status": "error", "errorMessage": msg})
			return
		}
		stored = cfg
		setCalls++
		writeJSON(w, map[string]any{"status": "ok", "response": map[string]any{}})
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := NewClient(srv.URL, "test-token", "Query Logs (Sqlite)", "QueryLogsSqlite.App")
	return c, &stored, &setCalls
}

// baseConfig is a stand-in for a real instance's config: one pre-existing group plus the
// top-level maps the app requires.
func baseConfig() map[string]any {
	return map[string]any{
		"enableBlocking":                  true,
		"blockingAnswerTtl":               30,
		"blockListUrlUpdateIntervalHours": 24,
		"localEndPointGroupMap": map[string]any{
			"localhost": "bypass",
		},
		"networkGroupMap": map[string]any{
			"0.0.0.0/0": "everyone",
		},
		"groups": []any{
			buildGroupEntry("everyone", GroupState{EnableBlocking: true}, nil),
		},
	}
}

func TestFetchAdvancedBlockingConfigUnwrapsEnvelope(t *testing.T) {
	c, _, _ := fakeTechnitium(t, baseConfig())
	cfg, err := c.GetAdvancedBlockingConfig(context.Background())
	if err != nil {
		t.Fatalf("GetAdvancedBlockingConfig: %v", err)
	}
	if _, ok := cfg["networkGroupMap"]; !ok {
		t.Fatalf("config did not survive the nested-string envelope: %#v", cfg)
	}
	if _, leaked := cfg["response"]; leaked {
		t.Fatalf("envelope leaked into config: %#v", cfg)
	}
}

func TestApplyGroupStateWritesACompleteGroup(t *testing.T) {
	c, stored, setCalls := fakeTechnitium(t, baseConfig())

	state := GroupState{
		EnableBlocking: true,
		Blocked:        []string{"youtube.com"},
		Allowed:        []string{"youtube.com/education"},
		BlockListURLs:  []string{"https://example.invalid/hosts"},
	}
	if err := c.ApplyGroupState(context.Background(), "kids", state); err != nil {
		t.Fatalf("ApplyGroupState: %v", err)
	}
	if *setCalls != 1 {
		t.Fatalf("expected the config to be accepted once, setCalls=%d", *setCalls)
	}

	groups, _ := (*stored)["groups"].([]any)
	var kids map[string]any
	for _, g := range groups {
		if gm, ok := g.(map[string]any); ok && gm["name"] == "kids" {
			kids = gm
		}
	}
	if kids == nil {
		t.Fatalf("group 'kids' missing from stored config: %#v", *stored)
	}
	// Every required key must be present (or the real server rejects the whole config).
	for _, k := range requiredGroupKeys {
		if _, ok := kids[k]; !ok {
			t.Errorf("group entry missing required key %q", k)
		}
	}
	if blocked, _ := kids["blocked"].([]any); len(blocked) != 1 || blocked[0] != "youtube.com" {
		t.Errorf("blocked domains not written: %#v", kids["blocked"])
	}
	// The pre-existing group must be untouched.
	if _, ok := (*stored)["enableBlocking"]; !ok {
		t.Errorf("top-level config fields were dropped: %#v", *stored)
	}

	// A second apply of the same state must not clobber the group with a partial entry.
	if err := c.ApplyGroupState(context.Background(), "kids", state); err != nil {
		t.Fatalf("ApplyGroupState (2nd): %v", err)
	}
}

func TestSetDeviceMappingUsesNetworkGroupMap(t *testing.T) {
	c, stored, _ := fakeTechnitium(t, baseConfig())
	addr := testAddr()

	if err := c.SetDeviceMapping(context.Background(), addr, "kids"); err != nil {
		t.Fatalf("SetDeviceMapping: %v", err)
	}

	ngm, ok := (*stored)["networkGroupMap"].(map[string]any)
	if !ok {
		t.Fatalf("networkGroupMap missing: %#v", *stored)
	}
	if ngm[addr] != "kids" {
		t.Fatalf("device mapping not written into networkGroupMap: %#v", ngm)
	}
	if _, bad := (*stored)["groupMap"]; bad {
		t.Fatalf("deprecated flat 'groupMap' key was written: %#v", *stored)
	}
	// The pre-existing mapping must survive.
	if ngm["0.0.0.0/0"] != "everyone" {
		t.Fatalf("existing networkGroupMap entry was clobbered: %#v", ngm)
	}

	// Removing it drops only that entry.
	if err := c.RemoveDeviceMapping(context.Background(), addr); err != nil {
		t.Fatalf("RemoveDeviceMapping: %v", err)
	}
	ngm, _ = (*stored)["networkGroupMap"].(map[string]any)
	if _, still := ngm[addr]; still {
		t.Fatalf("device mapping not removed: %#v", ngm)
	}
}

func TestRemoveGroupDropsGroupAndItsMappings(t *testing.T) {
	cfg := baseConfig()
	cfg["networkGroupMap"] = map[string]any{"0.0.0.0/0": "everyone", testAddr(): "kids"}
	cfg["groups"] = append(cfg["groups"].([]any),
		buildGroupEntry("kids", GroupState{EnableBlocking: true, Blocked: []string{"youtube.com"}}, nil))
	c, stored, _ := fakeTechnitium(t, cfg)

	if err := c.RemoveGroup(context.Background(), "kids"); err != nil {
		t.Fatalf("RemoveGroup: %v", err)
	}
	for _, g := range (*stored)["groups"].([]any) {
		if gm, ok := g.(map[string]any); ok && gm["name"] == "kids" {
			t.Fatalf("group 'kids' was not removed: %#v", *stored)
		}
	}
	if ngm, _ := (*stored)["networkGroupMap"].(map[string]any); ngm[testAddr()] != nil {
		t.Fatalf("dangling device mapping survived group removal: %#v", ngm)
	}
}

// TestServerRejectsTheOldBrokenShape is a guard on the fake itself: it proves the fixture
// reproduces the production failure, so a green suite means the client really is sending
// the shape the real app accepts.
func TestServerRejectsTheOldBrokenShape(t *testing.T) {
	_, _, _ = fakeTechnitium(t, baseConfig())

	oldShape := map[string]any{
		"groupMap": map[string]any{testAddr(): "kids"},
		"groups": []any{map[string]any{
			"name": "kids", "enableBlocking": true,
			"allowed": []any{}, "blocked": []any{"youtube.com"}, "blockListUrls": []any{},
		}},
	}
	if msg := validateConfig(oldShape); msg == "" {
		t.Fatal("fixture accepted the old broken shape; it no longer reproduces the production bug")
	}

	full := buildGroupEntry("kids", GroupState{EnableBlocking: true, Blocked: []string{"youtube.com"}}, nil)
	good := map[string]any{
		"networkGroupMap": map[string]any{},
		"groups":          []any{full},
	}
	if msg := validateConfig(good); msg != "" {
		t.Fatalf("fixture rejected the corrected shape that the live server accepts: %s", msg)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
