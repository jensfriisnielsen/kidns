package technitium

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

const advancedBlockingAppName = "Advanced Blocking"

// GroupState is the subset of a Technitium Advanced Blocking group's settings that the
// glue service manages. Field names on the wire are a best-effort reconstruction from
// the app's README/source (name, enableBlocking, allowed, blocked, blockListUrls,
// allowedRegex, blockedRegex, adblockListUrls per our research) rather than a live
// config export.
//
// TODO(verify): confirm exact field names/shape against a real instance (export a live
// config via GET /api/apps/config/get?name=Advanced%20Blocking once Technitium is
// running) before relying on this in production.
type GroupState struct {
	EnableBlocking bool
	Blocked        []string
	Allowed        []string
	BlockListURLs  []string
}

// fetchAdvancedBlockingConfig and pushAdvancedBlockingConfig assume c.mu is already held
// by the caller (ApplyGroupState / SetDeviceMapping / RemoveDeviceMapping / GetAdvancedBlockingConfig).

func (c *Client) fetchAdvancedBlockingConfig(ctx context.Context) (map[string]any, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/apps/config/get", url.Values{"name": {advancedBlockingAppName}}, &raw); err != nil {
		return nil, err
	}
	var cfg map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("decoding Advanced Blocking config: %w", err)
		}
	}
	if cfg == nil {
		cfg = map[string]any{}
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

	groups, _ := cfg["groups"].([]any)
	entry := groupStateToMap(groupName, state)

	found := false
	for i, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := gm["name"].(string); name == groupName {
			groups[i] = entry
			found = true
			break
		}
	}
	if !found {
		groups = append(groups, entry)
	}
	cfg["groups"] = groups

	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

// SetDeviceMapping read-modify-writes only the groupMap entry for a single IP (IP ->
// group name), leaving everything else untouched. Safe for concurrent use.
func (c *Client) SetDeviceMapping(ctx context.Context, ip, groupName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}

	groupMap, _ := cfg["groupMap"].(map[string]any)
	if groupMap == nil {
		groupMap = map[string]any{}
	}
	groupMap[ip] = groupName
	cfg["groupMap"] = groupMap

	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

// RemoveDeviceMapping removes a single IP's groupMap entry, e.g. when a device is deleted.
func (c *Client) RemoveDeviceMapping(ctx context.Context, ip string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cfg, err := c.fetchAdvancedBlockingConfig(ctx)
	if err != nil {
		return err
	}
	if groupMap, ok := cfg["groupMap"].(map[string]any); ok {
		delete(groupMap, ip)
		cfg["groupMap"] = groupMap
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
	if groupMap, ok := cfg["groupMap"].(map[string]any); ok {
		for ip, g := range groupMap {
			if name, _ := g.(string); name == groupName {
				delete(groupMap, ip)
			}
		}
		cfg["groupMap"] = groupMap
	}
	return c.pushAdvancedBlockingConfig(ctx, cfg)
}

func groupStateToMap(name string, state GroupState) map[string]any {
	return map[string]any{
		"name":           name,
		"enableBlocking": state.EnableBlocking,
		"allowed":        nonNilAny(state.Allowed),
		"blocked":        nonNilAny(state.Blocked),
		"blockListUrls":  nonNilAny(state.BlockListURLs),
	}
}

func nonNilAny(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
