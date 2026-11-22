package technitium

import (
	"context"
	"net/url"
	"strconv"
)

// SetGlobalTemporaryDisable is an optional, stronger global pause: Technitium's own
// server-wide temporaryDisableBlocking setting (independent of our per-group
// enableBlocking toggling in Advanced Blocking). The glue service's kill switch does NOT
// call this by default - our scheduler already achieves "pause everything" by setting
// enableBlocking=false on every managed group each tick, which is more surgical (it
// doesn't touch Technitium's global state, and composes correctly with the unrestricted
// profile). This is kept available as a belt-and-suspenders option for API users who want
// a harder stop regardless of per-group config.
//
// TODO(verify): confirm /api/settings/temporaryDisableBlocking's exact parameter name and
// behavior against a live instance before wiring this up anywhere.
func (c *Client) SetGlobalTemporaryDisable(ctx context.Context, minutes int) error {
	return c.post(ctx, "/api/settings/temporaryDisableBlocking", url.Values{
		"minutes": {strconv.Itoa(minutes)},
	}, nil)
}

// ResumeGlobalBlocking undoes SetGlobalTemporaryDisable early.
func (c *Client) ResumeGlobalBlocking(ctx context.Context) error {
	return c.post(ctx, "/api/settings/set", url.Values{
		"enableBlocking": {"true"},
	}, nil)
}
