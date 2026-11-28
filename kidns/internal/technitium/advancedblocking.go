package technitium

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

const advancedBlockingAppName = "Advanced Blocking"

// GroupState is the subset of a Technitium Advanced Blocking group's settings that the
// glue service manages. Field names and the surrounding config shape were verified
// against a live Advanced Blocking 11.2.1 instance (mon).
type GroupState struct {
	EnableBlocking bool
	Blocked        []string
	Allowed        []string
	BlockListURLs  []string
}

// groupListKeys are the group keys the Advanced Blocking app reads with a helper that
// THROWS when the key is absent - `jsonGroup.ReadArray(...)` surfaces a .NET
// KeyNotFoundException over the API as "The given key was not present in the dictionary".
// A single group entry missing any of them makes POST /api/apps/config/set reject the
// WHOLE config, so every entry we write must carry all of them. Verified live: an entry
// with only name/enableBlocking/allowed/blocked/blockListUrls is rejected; adding these
// six keys as empty lists makes the same config accepted. (`blockListUrls` is in the
// managed set below and is always written, so it is not repeated here.)
var groupListKeys = []string{
	"allowListUrls", "allowedRegex", "blockedRegex",
	"regexAllowListUrls", "regexBlockListUrls", "adblockListUrls",
}

// buildGroupEntry returns a complete Advanced Blocking group entry. `existing` (nil when
// the group is new) supplies values for keys the glue does not manage, so a group an
// admin tuned in the Technitium console keeps those settings across a rewrite.
func buildGroupEntry(name string, state GroupState, existing map[string]any) map[string]any {
	entry := map[string]any{}
	for k, v := range existing {
		entry[k] = v
	}
	entry["name"] = name
	entry["enableBlocking"] = state.EnableBlocking
	entry["allowed"] = nonNilAny(state.Allowed)
	entry["blocked"] = nonNilAny(state.Blocked)
	entry["blockListUrls"] = nonNilAny(state.BlockListURLs)

	// Keys the app requires to be present (groupListKeys) plus the scalar defaults it
	// falls back on when absent. Only fill what is missing, so an existing group's
	// values survive a rewrite.
	for _, k := range groupListKeys {
		if _, ok := entry[k]; !ok {
			entry[k] = []any{}
		}
	}
	if _, ok := entry["allowTxtBlockingReport"]; !ok {
		entry["allowTxtBlockingReport"] = true
	}
	if _, ok := entry["blockAsNxDomain"]; !ok {
		// NXDOMAIN for blocked names - an unambiguous block, and the app's own shipped
		// default config uses it for every group.
		entry["blockAsNxDomain"] = true
	}
	if _, ok := entry["blockingAddresses"]; !ok {
		entry["blockingAddresses"] = []any{}
	}
	return entry
}

// ensureGroupMaps makes sure the top-level client maps the app requires are present as
// objects. The app reads `networkGroupMap` with a helper that throws when the key is
// absent (same "given key was not present" error), so a config we fetched that somehow
// lacks it must be repaired before we push it back.
func ensureGroupMaps(cfg map[string]any) {
	for _, k := range []string{"networkGroupMap", "localEndPointGroupMap"} {
		if _, ok := cfg[k].(map[string]any); !ok {
			cfg[k] = map[string]any{}
		}
	}
}

// fetchAdvancedBlockingConfig reads the app's config. Technitium wraps it as
// {"status":"ok","response":{"config":"<the config as a JSON STRING>"}} - the inner value
// is a STRING holding JSON, not an object, so it needs a second decode (verified on
// 11.2.1). An object is tolerated too, in case a future version nests it directly.
//
// fetchAdvancedBlockingConfig and pushAdvancedBlockingConfig assume c.mu is already held
// by the caller (ApplyGroupState / SetDeviceMapping / RemoveDeviceMapping / GetAdvancedBlockingConfig).
func (c *Client) fetchAdvancedBlockingConfig(ctx context.Context) (map[string]any, error) {
	var env struct {
		Response struct {
			Config json.RawMessage `json:"config"`
		} `json:"response"`
	}
	if err := c.get(ctx, "/api/apps/config/get", url.Values{"name": {advancedBlockingAppName}}, &env); err != nil {
		return nil, err
	}

	raw := env.Response.Config
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	if raw[0] == '"' {
		var asString string
		if err := json.Unmarshal(raw, &asString); err != nil {
			return nil, fmt.Errorf("decoding Advanced Blocking config string: %w", err)
		}
		raw = json.RawMessage(asString)
	}

	cfg := map[string]any{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("decoding Advanced Blocking config: %w", err)
	}
	return cfg, nil
}

func (c *Client) pushAdvancedBlockingConfig(ctx context.Context, cfg map[string]any) error {
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return c.post(ctx, "/api/apps/config/set", url.Values{
		"name":   {advancedBlockingAppName},
		"config": {string(encoded)},
	}, nil)
}

// GetAdvancedBlockingConfig returns the whole app config, mainly useful for
// debugging/inspection. Normal operation goes through ApplyGroupState/SetDeviceMapping.
func (c *Client) GetAdvancedBlockingConfig(ctx context.Context) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fetchAdvancedBlockingConfig(ctx)
}

// ApplyGroupState read-modify-writes the Advanced Blocking config, replacing only the
// named group's entry (creating it if absent) and leaving every other group and every
// other top-level field exactly as fetched - so other Technitium config this app may hold
// (for groups we don't manage) is never clobbered. Safe for concurrent use.
func (c *Client) ApplyGroupState(ctx context.Context, groupName string, state GroupState) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}
	ensureGroupMaps(cfg)

	groups, _ := cfg["groups"].([]any)

	found := false
	for i, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := gm["name"].(string); name == groupName {
			groups[i] = buildGroupEntry(groupName, state, gm)
			found = true
			break
		}
	}
	if !found {
		groups = append(groups, buildGroupEntry(groupName, state, nil))
	}
	cfg["groups"] = groups

	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

// SetDeviceMapping read-modify-writes only the networkGroupMap entry for a single IP
// (IP -> group name), leaving everything else untouched. Advanced Blocking keys clients
// on IP/subnet via `networkGroupMap`; there is no `groupMap`. Safe for concurrent use.
func (c *Client) SetDeviceMapping(ctx context.Context, ip, groupName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}
	ensureGroupMaps(cfg)

	groupMap, _ := cfg["networkGroupMap"].(map[string]any)
	groupMap[ip] = groupName
	cfg["networkGroupMap"] = groupMap

	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

// RemoveDeviceMapping removes a single IP's networkGroupMap entry, e.g. when a device is deleted.
func (c *Client) RemoveDeviceMapping(ctx context.Context, ip string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}
	ensureGroupMaps(cfg)

	if groupMap, ok := cfg["networkGroupMap"].(map[string]any); ok {
		delete(groupMap, ip)
		cfg["networkGroupMap"] = groupMap
	}
	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

// RemoveGroup deletes a group from the Advanced Blocking config and drops any device
// mappings that pointed at it. Best-effort cleanup when a profile is deleted; the glue
// store stays the source of truth either way.
func (c *Client) RemoveGroup(ctx context.Context, groupName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}
	ensureGroupMaps(cfg)

	groups, _ := cfg["groups"].([]any)
	kept := make([]any, 0, len(groups))
	for _, g := range groups {
		if gm, ok := g.(map[string]any); ok {
			if name, _ := gm["name"].(string); name == groupName {
				continue
			}
		}
		kept = append(kept, g)
	}
	cfg["groups"] = kept

	if groupMap, ok := cfg["networkGroupMap"].(map[string]any); ok {
		for ip, g := range groupMap {
			if name, _ := g.(string); name == groupName {
				delete(groupMap, ip)
			}
		}
		cfg["networkGroupMap"] = groupMap
	}
	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

func nonNilAny(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
