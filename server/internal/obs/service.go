// Package obs is the Observability module (orbit.obs): HTTP uptime
// monitors whose state transitions publish platform events, so alerting is
// just a workflow ("monitor.down → Slack"). Replaces a Pingdom/UptimeRobot
// subscription (docs/plans/v1.3.0-observability.md).
package obs

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-org/orbit/server/internal/events"
	"github.com/orbit-org/orbit/server/internal/modules"
)

// ModuleID is the catalog identifier.
const ModuleID = "orbit.obs"

var (
	// ErrForbidden is returned for non-members.
	ErrForbidden = errors.New("you are not a member of this workspace")
	// ErrNotFound is returned for missing monitors or pages.
	ErrNotFound = errors.New("not found")
	// ErrInvalidInput covers validation failures.
	ErrInvalidInput = errors.New("invalid input")
)

// Monitor is one HTTP check with its runtime state.
type Monitor struct {
	ID                 string     `json:"id"`
	WorkspaceID        string     `json:"workspaceId"`
	Name               string     `json:"name"`
	URL                string     `json:"url"`
	IntervalSec        int        `json:"intervalSec"`
	ExpectedStatus     int        `json:"expectedStatus"`
	ExpectedSubstring  string     `json:"expectedSubstring"`
	Enabled            bool       `json:"enabled"`
	ShowOnStatusPage   bool       `json:"showOnStatusPage"`
	LastStatus         string     `json:"lastStatus"` // never | up | down
	ConsecutiveFailures int        `json:"consecutiveFailures"`
	LastCheckedAt      *time.Time `json:"lastCheckedAt"`
	// Uptime24h is the percentage of passing checks in the last 24h
	// (100 when there is no history yet).
	Uptime24h  float64   `json:"uptime24h"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// CheckResult is one recorded probe.
type CheckResult struct {
	OK         bool      `json:"ok"`
	StatusCode int       `json:"statusCode"`
	Error      string    `json:"error"`
	DurationMs int       `json:"durationMs"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Incident is a down interval.
type Incident struct {
	ID         string     `json:"id"`
	StartedAt  time.Time  `json:"startedAt"`
	ResolvedAt *time.Time `json:"resolvedAt"`
	LastError  string     `json:"lastError"`
}

// Service implements the Observability module backend.
type Service struct {
	pool   *pgxpool.Pool
	events *events.Service
	mods   *modules.Service
}

func NewService(pool *pgxpool.Pool, events *events.Service, mods *modules.Service) *Service {
	return &Service{pool: pool, events: events, mods: mods}
}

// Enabled reports whether the module is installed and enabled.
func (s *Service) Enabled(ctx context.Context, workspaceID string) bool {
	return s.mods.IsEnabled(ctx, workspaceID, ModuleID)
}

// Cleanup drops all module data for a workspace on uninstall.
func (s *Service) Cleanup(ctx context.Context, workspaceID string) error {
	for _, table := range []string{"monitor_results", "monitor_incidents", "monitors", "status_pages"} {
		if _, err := s.pool.Exec(ctx, "DELETE FROM "+table+" WHERE workspace_id = $1", workspaceID); err != nil {
			return fmt.Errorf("cleanup %s: %w", table, err)
		}
	}
	return nil
}

func (s *Service) requireMember(ctx context.Context, userID, workspaceID string) error {
	var exists bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM memberships WHERE workspace_id = $1 AND user_id = $2)`,
		workspaceID, userID,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check membership: %w", err)
	}
	if !exists {
		return ErrForbidden
	}
	return nil
}

// CreateMonitor validates and stores a new check.
func (s *Service) CreateMonitor(ctx context.Context, userID, workspaceID, name, rawURL string, intervalSec, expectedStatus int, expectedSubstring string, showOnStatusPage bool) (Monitor, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return Monitor{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 120 {
		return Monitor{}, ErrInvalidInput
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Monitor{}, ErrInvalidInput
	}
	if intervalSec < 60 || intervalSec > 86400 {
		return Monitor{}, ErrInvalidInput
	}
	if expectedStatus < 100 || expectedStatus > 599 {
		return Monitor{}, ErrInvalidInput
	}
	if len(expectedSubstring) > 200 {
		return Monitor{}, ErrInvalidInput
	}

	m, err := scanMonitor(s.pool.QueryRow(ctx,
		`INSERT INTO monitors (workspace_id, name, url, interval_sec, expected_status, expected_substring, show_on_status_page, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 RETURNING id::text, workspace_id::text, name, url, interval_sec, expected_status, expected_substring, enabled, show_on_status_page, last_status, consecutive_failures, last_checked_at, created_at, updated_at,
		           COALESCE((
		             SELECT round(100.0 * count(*) FILTER (WHERE r.ok) / nullif(count(*), 0))
		             FROM monitor_results r WHERE r.monitor_id = monitors.id AND r.created_at > now() - interval '24 hours'
		           ), 100)`,
		workspaceID, name, rawURL, intervalSec, expectedStatus, expectedSubstring, showOnStatusPage, userID,
	))
	if err != nil {
		return Monitor{}, fmt.Errorf("insert monitor: %w", err)
	}
	return m, nil
}

// ListMonitors returns the workspace's monitors, newest first, with
// computed 24h uptime.
func (s *Service) ListMonitors(ctx context.Context, userID, workspaceID string) ([]Monitor, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT m.id::text, m.workspace_id::text, m.name, m.url, m.interval_sec, m.expected_status, m.expected_substring,
		        m.enabled, m.show_on_status_page, m.last_status, m.consecutive_failures, m.last_checked_at, m.created_at, m.updated_at,
		        COALESCE((
		          SELECT round(100.0 * count(*) FILTER (WHERE r.ok) / nullif(count(*), 0))
		          FROM monitor_results r WHERE r.monitor_id = m.id AND r.created_at > now() - interval '24 hours'
		        ), 100)
		 FROM monitors m WHERE m.workspace_id = $1 ORDER BY m.created_at DESC`,
		workspaceID,
	)
	if err != nil {
		return nil, fmt.Errorf("list monitors: %w", err)
	}
	defer rows.Close()

	items := []Monitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, fmt.Errorf("scan monitor: %w", err)
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

// GetMonitor returns one monitor with its recent results and incidents.
func (s *Service) GetMonitor(ctx context.Context, userID, workspaceID, monitorID string) (Monitor, []CheckResult, []Incident, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return Monitor{}, nil, nil, err
	}
	m, err := scanMonitor(s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, name, url, interval_sec, expected_status, expected_substring,
		        enabled, show_on_status_page, last_status, consecutive_failures, last_checked_at, created_at, updated_at,
		        COALESCE((
		          SELECT round(100.0 * count(*) FILTER (WHERE r.ok) / nullif(count(*), 0))
		          FROM monitor_results r WHERE r.monitor_id = monitors.id AND r.created_at > now() - interval '24 hours'
		        ), 100)
		 FROM monitors WHERE id = $1 AND workspace_id = $2`,
		monitorID, workspaceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, nil, nil, ErrNotFound
	}
	if err != nil {
		return Monitor{}, nil, nil, fmt.Errorf("get monitor: %w", err)
	}

	results := []CheckResult{}
	rows, err := s.pool.Query(ctx,
		`SELECT ok, status_code, error, duration_ms, created_at
		 FROM monitor_results WHERE monitor_id = $1 ORDER BY created_at DESC LIMIT 100`,
		monitorID,
	)
	if err != nil {
		return Monitor{}, nil, nil, fmt.Errorf("list results: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r CheckResult
		if err := rows.Scan(&r.OK, &r.StatusCode, &r.Error, &r.DurationMs, &r.CreatedAt); err != nil {
			return Monitor{}, nil, nil, fmt.Errorf("scan result: %w", err)
		}
		results = append(results, r)
	}
	if err := rows.Err(); err != nil {
		return Monitor{}, nil, nil, err
	}

	incidents := []Incident{}
	irows, err := s.pool.Query(ctx,
		`SELECT id::text, started_at, resolved_at, last_error
		 FROM monitor_incidents WHERE monitor_id = $1 ORDER BY started_at DESC LIMIT 20`,
		monitorID,
	)
	if err != nil {
		return Monitor{}, nil, nil, fmt.Errorf("list incidents: %w", err)
	}
	defer irows.Close()
	for irows.Next() {
		var i Incident
		if err := irows.Scan(&i.ID, &i.StartedAt, &i.ResolvedAt, &i.LastError); err != nil {
			return Monitor{}, nil, nil, fmt.Errorf("scan incident: %w", err)
		}
		incidents = append(incidents, i)
	}
	return m, results, incidents, irows.Err()
}

// UpdateMonitor applies a partial update: only non-zero fields change.
// Enabling a monitor resets its due time so it runs immediately.
func (s *Service) UpdateMonitor(ctx context.Context, userID, workspaceID, monitorID string, name, rawURL *string, intervalSec, expectedStatus *int, expectedSubstring *string, enabled, showOnStatusPage *bool) (Monitor, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return Monitor{}, err
	}
	// Load the monitor first for a clean not-found check.
	_, err := scanMonitor(s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, name, url, interval_sec, expected_status, expected_substring,
		        enabled, show_on_status_page, last_status, consecutive_failures, last_checked_at, created_at, updated_at, 100
		 FROM monitors WHERE id = $1 AND workspace_id = $2`,
		monitorID, workspaceID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrNotFound
	}
	if err != nil {
		return Monitor{}, fmt.Errorf("load monitor: %w", err)
	}

	if name != nil {
		n := strings.TrimSpace(*name)
		if n == "" || len(n) > 120 {
			return Monitor{}, ErrInvalidInput
		}
	}
	if rawURL != nil {
		u, err := url.Parse(*rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Monitor{}, ErrInvalidInput
		}
	}
	if intervalSec != nil && (*intervalSec < 60 || *intervalSec > 86400) {
		return Monitor{}, ErrInvalidInput
	}
	if expectedStatus != nil && (*expectedStatus < 100 || *expectedStatus > 599) {
		return Monitor{}, ErrInvalidInput
	}
	if expectedSubstring != nil && len(*expectedSubstring) > 200 {
		return Monitor{}, ErrInvalidInput
	}

	sets := []string{"updated_at = now()"}
	args := []any{}
	add := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if name != nil {
		add("name", strings.TrimSpace(*name))
	}
	if rawURL != nil {
		add("url", *rawURL)
	}
	if intervalSec != nil {
		add("interval_sec", *intervalSec)
	}
	if expectedStatus != nil {
		add("expected_status", *expectedStatus)
	}
	if expectedSubstring != nil {
		add("expected_substring", *expectedSubstring)
	}
	if enabled != nil {
		add("enabled", *enabled)
		if *enabled {
			sets = append(sets, "next_due_at = now()")
		}
	}
	if showOnStatusPage != nil {
		add("show_on_status_page", *showOnStatusPage)
	}
	args = append(args, monitorID, workspaceID)

	m, err := scanMonitor(s.pool.QueryRow(ctx,
		`UPDATE monitors SET `+strings.Join(sets, ", ")+
			` WHERE id = $`+fmt.Sprint(len(args)-1)+` AND workspace_id = $`+fmt.Sprint(len(args))+
			` RETURNING id::text, workspace_id::text, name, url, interval_sec, expected_status, expected_substring,
			        enabled, show_on_status_page, last_status, consecutive_failures, last_checked_at, created_at, updated_at,
			        COALESCE((
			          SELECT round(100.0 * count(*) FILTER (WHERE r.ok) / nullif(count(*), 0))
			          FROM monitor_results r WHERE r.monitor_id = monitors.id AND r.created_at > now() - interval '24 hours'
			        ), 100)`,
		args...))
	if err != nil {
		return Monitor{}, fmt.Errorf("update monitor: %w", err)
	}
	return m, nil
}

// DeleteMonitor removes a monitor and its history.
func (s *Service) DeleteMonitor(ctx context.Context, userID, workspaceID, monitorID string) error {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM monitors WHERE id = $1 AND workspace_id = $2`, monitorID, workspaceID)
	if err != nil {
		return fmt.Errorf("delete monitor: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// rowScanner is satisfied by both pgx.Row and pgx.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// StatusPage is the workspace's public status page registration.
type StatusPage struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspaceId"`
	Title       string    `json:"title"`
	Token       string    `json:"token"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// StatusPageData is the public payload rendered by the SPA on secret URLs.
// Monitor IDs are not exposed publicly.
type StatusPageData struct {
	Title     string    `json:"title"`
	Monitors  []StatusMonitorEntry `json:"monitors"`
	Incidents []StatusIncidentEntry `json:"incidents"`
}

// StatusMonitorEntry is one monitor as shown publicly.
type StatusMonitorEntry struct {
	Name         string     `json:"name"`
	URL          string     `json:"url"`
	Status       string     `json:"status"` // up | down | never
	Uptime24h    float64    `json:"uptime24h"`
	LastCheckedAt *time.Time `json:"lastCheckedAt"`
}

// StatusIncidentEntry is one incident shown publicly.
type StatusIncidentEntry struct {
	MonitorName string     `json:"monitorName"`
	StartedAt   time.Time  `json:"startedAt"`
	ResolvedAt  *time.Time `json:"resolvedAt"`
}

// EnsureStatusPage returns the workspace's status page, creating it (with
// a fresh secret token) on first use.
func (s *Service) EnsureStatusPage(ctx context.Context, userID, workspaceID string, title string) (StatusPage, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return StatusPage{}, err
	}
	if existing, ok, err := s.statusPageFor(ctx, workspaceID); err != nil {
		return StatusPage{}, err
	} else if ok {
		return existing, nil
	}
	if title == "" {
		title = "Status"
	}
	if len(title) > 120 {
		return StatusPage{}, ErrInvalidInput
	}
	token, err := randomToken()
	if err != nil {
		return StatusPage{}, err
	}
	var p StatusPage
	err = s.pool.QueryRow(ctx,
		`INSERT INTO status_pages (workspace_id, title, token)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (workspace_id) DO UPDATE SET updated_at = now()
		 RETURNING id::text, workspace_id::text, title, token, updated_at`,
		workspaceID, title, token,
	).Scan(&p.ID, &p.WorkspaceID, &p.Title, &p.Token, &p.UpdatedAt)
	if err != nil {
		return StatusPage{}, fmt.Errorf("insert status page: %w", err)
	}
	return p, nil
}

// UpdateStatusPageTitle renames the page.
func (s *Service) UpdateStatusPageTitle(ctx context.Context, userID, workspaceID, title string) (StatusPage, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return StatusPage{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 120 {
		return StatusPage{}, ErrInvalidInput
	}
	var p StatusPage
	err := s.pool.QueryRow(ctx,
		`UPDATE status_pages SET title = $2, updated_at = now() WHERE workspace_id = $1
		 RETURNING id::text, workspace_id::text, title, token, updated_at`,
		workspaceID, title,
	).Scan(&p.ID, &p.WorkspaceID, &p.Title, &p.Token, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return StatusPage{}, ErrNotFound
	}
	if err != nil {
		return StatusPage{}, fmt.Errorf("update status page: %w", err)
	}
	return p, nil
}

func (s *Service) statusPageFor(ctx context.Context, workspaceID string) (StatusPage, bool, error) {
	var p StatusPage
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, title, token, updated_at
		 FROM status_pages WHERE workspace_id = $1`, workspaceID,
	).Scan(&p.ID, &p.WorkspaceID, &p.Title, &p.Token, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return StatusPage{}, false, nil
	}
	if err != nil {
		return StatusPage{}, false, fmt.Errorf("load status page: %w", err)
	}
	return p, true, nil
}

// StatusPageData assembles the public payload for a token.
func (s *Service) StatusPageData(ctx context.Context, token string) (StatusPageData, error) {
	var data StatusPageData
	var wsID string
	if err := s.pool.QueryRow(ctx,
		`SELECT workspace_id::text, title FROM status_pages WHERE token = $1`, token,
	).Scan(&wsID, &data.Title); err != nil {
		return StatusPageData{}, ErrNotFound
	}

	rows, err := s.pool.Query(ctx,
		`SELECT name, url, last_status, last_checked_at,
		        COALESCE((
		          SELECT round(100.0 * count(*) FILTER (WHERE r.ok) / nullif(count(*), 0))
		          FROM monitor_results r WHERE r.monitor_id = monitors.id AND r.created_at > now() - interval '24 hours'
		        ), 100)
		 FROM monitors WHERE workspace_id = $1 AND show_on_status_page AND enabled
		 ORDER BY name`, wsID,
	)
	if err != nil {
		return StatusPageData{}, fmt.Errorf("status monitors: %w", err)
	}
	defer rows.Close()
	data.Monitors = []StatusMonitorEntry{}
	for rows.Next() {
		var e StatusMonitorEntry
		if err := rows.Scan(&e.Name, &e.URL, &e.Status, &e.LastCheckedAt, &e.Uptime24h); err != nil {
			return StatusPageData{}, err
		}
		data.Monitors = append(data.Monitors, e)
	}
	if err := rows.Err(); err != nil {
		return StatusPageData{}, err
	}

	irows, err := s.pool.Query(ctx,
		`SELECT m.name, i.started_at, i.resolved_at
		 FROM monitor_incidents i JOIN monitors m ON m.id = i.monitor_id
		 WHERE i.workspace_id = $1 AND m.show_on_status_page AND m.enabled
		 ORDER BY i.started_at DESC LIMIT 10`, wsID,
	)
	if err != nil {
		return StatusPageData{}, fmt.Errorf("status incidents: %w", err)
	}
	defer irows.Close()
	data.Incidents = []StatusIncidentEntry{}
	for irows.Next() {
		var e StatusIncidentEntry
		if err := irows.Scan(&e.MonitorName, &e.StartedAt, &e.ResolvedAt); err != nil {
			return StatusPageData{}, err
		}
		data.Incidents = append(data.Incidents, e)
	}
	return data, irows.Err()
}

// randomToken mints a URL-safe secret.
func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func scanMonitor(row rowScanner) (Monitor, error) {
	var m Monitor
	err := row.Scan(&m.ID, &m.WorkspaceID, &m.Name, &m.URL, &m.IntervalSec, &m.ExpectedStatus,
		&m.ExpectedSubstring, &m.Enabled, &m.ShowOnStatusPage, &m.LastStatus, &m.ConsecutiveFailures,
		&m.LastCheckedAt, &m.CreatedAt, &m.UpdatedAt, &m.Uptime24h)
	return m, err
}
