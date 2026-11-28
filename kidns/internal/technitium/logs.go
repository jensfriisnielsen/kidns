package technitium

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LogEntry is one DNS query log entry, normalized from Technitium's query-log response.
//
// CONFIRMED against APIDOCS.md's "Query Logs API" section: `/api/logs/query` requires
// `name` (the installed query-log app's display name, e.g. "Query Logs (Sqlite)") and
// `classPath` (its .NET class path, e.g. "QueryLogsSqlite.App" - confirmed from that
// app's source, `namespace QueryLogsSqlite { class App }`) as mandatory parameters, not
// optional. There is no `blocked` boolean field; blocking is signaled by `responseType`
// being "Blocked", "UpstreamBlocked", or "CacheBlocked".
type LogEntry struct {
	Timestamp time.Time `json:"timestamp"`
	ClientIP  string    `json:"client_ip"`
	QName     string    `json:"qname"`
	QType     string    `json:"qtype"`
	Blocked   bool      `json:"blocked"`
}

type rawLogEntry struct {
	Timestamp    string `json:"timestamp"`
	ClientIP     string `json:"clientIpAddress"`
	QName        string `json:"qname"`
	QType        string `json:"qtype"`
	ResponseType string `json:"responseType"`
}

type rawLogResponse struct {
	Response struct {
		Entries []rawLogEntry `json:"entries"`
	} `json:"response"`
}

// QueryLogs returns log entries with a timestamp in [start, end], newest last.
func (c *Client) QueryLogs(ctx context.Context, start, end time.Time) ([]LogEntry, error) {
	return c.queryLogs(ctx, start, end, false)
}

// QueryLogsNewest returns log entries in [start, end], newest first. The query-log API
// caps a page at 1000 rows and has no cursor, so when a window may hold more than that,
// newest-first is what keeps the recent activity - ascending order would fill the page
// with the start of the window and hide everything since. The discovery view uses this.
func (c *Client) QueryLogsNewest(ctx context.Context, start, end time.Time) ([]LogEntry, error) {
	return c.queryLogs(ctx, start, end, true)
}

func (c *Client) queryLogs(ctx context.Context, start, end time.Time, descending bool) ([]LogEntry, error) {
	q := url.Values{
		"name":            {c.logAppName},
		"classPath":       {c.logAppClassPath},
		"start":           {start.UTC().Format(time.RFC3339)},
		"end":             {end.UTC().Format(time.RFC3339)},
		"entriesPerPage":  {"1000"},
		"descendingOrder": {strconv.FormatBool(descending)},
	}

	var resp rawLogResponse
	if err := c.get(ctx, "/api/logs/query", q, &resp); err != nil {
		return nil, fmt.Errorf("querying logs: %w", err)
	}

	out := make([]LogEntry, 0, len(resp.Response.Entries))
	for _, e := range resp.Response.Entries {
		ts, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			// Skip entries we can't timestamp rather than failing the whole poll.
			continue
		}
		out = append(out, LogEntry{
			Timestamp: ts,
			ClientIP:  e.ClientIP,
			QName:     e.QName,
			QType:     e.QType,
			Blocked:   isBlockedResponseType(e.ResponseType),
		})
	}
	return out, nil
}

func isBlockedResponseType(responseType string) bool {
	switch strings.ToLower(responseType) {
	case "blocked", "upstreamblocked", "cacheblocked":
		return true
	default:
		return false
	}
}
