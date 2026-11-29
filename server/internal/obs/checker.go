// The checker worker: claims due monitors, probes them, and records
// results with transactional state transitions — monitor.down and
// monitor.recovered events commit with the result rows they describe.
package obs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/orbit-org/orbit/server/internal/events"
)

// FailureThreshold is how many consecutive failures mark a monitor down.
// One lost packet should never page anyone; two in a row means it.
const FailureThreshold = 2

// maxProbeConcurrency bounds parallel checks.
const maxProbeConcurrency = 10

// RunChecker drives the check loop until the context is cancelled. Safe to
// run once per process; next_due_at is the durable cursor, so a restarted
// server resumes exactly where it stopped.
func (s *Service) RunChecker(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.ProcessDue(ctx); err != nil {
				slog.Error("obs checker", "error", err)
			}
		}
	}
}

// ProcessDue claims and executes every due, enabled monitor in workspaces
// where the module is enabled. Returns the number of checks performed.
func (s *Service) ProcessDue(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, workspace_id::text, name, url, interval_sec, expected_status, expected_substring,
		        enabled, show_on_status_page, last_status, consecutive_failures, last_checked_at, created_at, updated_at, 100
		 FROM monitors
		 WHERE enabled AND next_due_at <= now()
		 ORDER BY next_due_at
		 LIMIT 50`)
	if err != nil {
		return 0, err
	}
	var due []Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		due = append(due, m)
	}
	rows.Close()

	count := 0
	sem := make(chan struct{}, maxProbeConcurrency)
	var wg sync.WaitGroup
	for _, m := range due {
		// Only run monitors in workspaces where the module is enabled.
		if !s.Enabled(ctx, m.WorkspaceID) {
			continue
		}
		wg.Add(1)
		go func(m Monitor) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.checkOne(ctx, m)
		}(m)
		count++
	}
	wg.Wait()
	return count, nil
}

// checkOne probes one monitor and applies the state transition with
// transactional events. Failures here are logged, never propagated: the
// checker must keep running.
func (s *Service) checkOne(ctx context.Context, m Monitor) {
	res := probe(ctx, m)

	// Project the new state before touching the database.
	failures := m.ConsecutiveFailures
	prevStatus := m.LastStatus
	newStatus := prevStatus
	var downEvent, recoveredEvent bool
	if res.OK {
		failures = 0
		if prevStatus == "down" {
			newStatus = "up"
			recoveredEvent = true
		} else {
			// never/up stays up; never->up publishes nothing (the
			// monitor was never announced as down).
			newStatus = "up"
		}
	} else {
		failures++
		if failures >= FailureThreshold && prevStatus != "down" {
			newStatus = "down"
			downEvent = true
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		slog.Error("obs checker: begin", "monitor", m.ID, "error", err)
		return
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx,
		`INSERT INTO monitor_results (monitor_id, ok, status_code, error, duration_ms)
		 VALUES ($1, $2, $3, $4, $5)`,
		m.ID, res.OK, res.StatusCode, res.Error, res.DurationMs,
	); err != nil {
		slog.Error("obs checker: insert result", "monitor", m.ID, "error", err)
		return
	}

	if downEvent {
		if _, err := tx.Exec(ctx,
			`INSERT INTO monitor_incidents (monitor_id, workspace_id, last_error)
			 VALUES ($1, $2, $3)`,
			m.ID, m.WorkspaceID, res.Error,
		); err != nil {
			slog.Error("obs checker: open incident", "monitor", m.ID, "error", err)
			return
		}
	}
	if recoveredEvent {
		if _, err := tx.Exec(ctx,
			`UPDATE monitor_incidents SET resolved_at = now() WHERE monitor_id = $1 AND resolved_at IS NULL`,
			m.ID,
		); err != nil {
			slog.Error("obs checker: close incident", "monitor", m.ID, "error", err)
			return
		}
	}

	payload := map[string]any{
		"monitorId":  m.ID,
		"name":       m.Name,
		"url":        m.URL,
		"statusCode": res.StatusCode,
		"error":      res.Error,
	}
	if downEvent {
		payload["consecutiveFailures"] = failures
		if err := s.events.PublishTx(ctx, tx, events.Event{
			Type:        "monitor.down",
			WorkspaceID: m.WorkspaceID,
			Payload:     payload,
		}); err != nil {
			slog.Error("obs checker: publish down event", "monitor", m.ID, "error", err)
			return
		}
	}
	if recoveredEvent {
		if err := s.events.PublishTx(ctx, tx, events.Event{
			Type:        "monitor.recovered",
			WorkspaceID: m.WorkspaceID,
			Payload:     payload,
		}); err != nil {
			slog.Error("obs checker: publish recovered event", "monitor", m.ID, "error", err)
			return
		}
	}

	if _, err := tx.Exec(ctx,
		`UPDATE monitors
		 SET last_status = $2, consecutive_failures = $3, last_checked_at = now(),
		     next_due_at = now() + make_interval(secs => interval_sec)
		 WHERE id = $1`,
		m.ID, newStatus, failures,
	); err != nil {
		slog.Error("obs checker: update state", "monitor", m.ID, "error", err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		slog.Error("obs checker: commit", "monitor", m.ID, "error", err)
		return
	}

	if downEvent {
		slog.Info("monitor down", "monitor", m.Name, "workspace", m.WorkspaceID)
	}
	if recoveredEvent {
		slog.Info("monitor recovered", "monitor", m.Name, "workspace", m.WorkspaceID)
	}
}

// probe performs the HTTP check. Timeout is half the interval, capped at
// 10 seconds: a probe must never overlap the next due time.
func probe(ctx context.Context, m Monitor) CheckResult {
	timeout := time.Duration(m.IntervalSec/2) * time.Second
	if timeout > 10*time.Second {
		timeout = 10 * time.Second
	}
	if timeout < 2*time.Second {
		timeout = 2 * time.Second
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, m.URL, nil)
	if err != nil {
		return CheckResult{OK: false, Error: err.Error(), CreatedAt: start}
	}
	req.Header.Set("User-Agent", "ORBIT-Observer/1.0")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return CheckResult{OK: false, Error: err.Error(), CreatedAt: start}
	}
	defer resp.Body.Close()

	res := CheckResult{OK: resp.StatusCode == m.ExpectedStatus, StatusCode: resp.StatusCode, CreatedAt: start}
	if !res.OK {
		res.Error = "unexpected status"
	}
	if m.ExpectedSubstring != "" {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if !strings.Contains(string(body), m.ExpectedSubstring) {
			res.OK = false
			res.Error = "expected content not found"
		}
	}
	res.DurationMs = int(time.Since(start).Milliseconds())
	return res
}
