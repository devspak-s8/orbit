package obs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-org/orbit/server/internal/automation"
	"github.com/orbit-org/orbit/server/internal/config"
	"github.com/orbit-org/orbit/server/internal/db"
	"github.com/orbit-org/orbit/server/internal/events"
	"github.com/orbit-org/orbit/server/internal/identity"
	"github.com/orbit-org/orbit/server/internal/modules"
	"github.com/orbit-org/orbit/server/internal/workspaces"
)

type env struct {
	svc     *Service
	pool    *pgxpool.Pool
	events  *events.Service
	mods    *modules.Service
	userID  string
	wsID    string
	cleanup func()
	ctx     context.Context
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	cfg := config.Load()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatalf("connect database (is `docker compose up -d db` running?): %v", err)
	}
	if err := db.Migrate(ctx, cfg.DatabaseURL); err != nil {
		pool.Close()
		t.Fatalf("migrate: %v", err)
	}

	ident := identity.NewService(pool, 24*time.Hour)
	wsSvc := workspaces.NewService(pool)
	catalog, err := modules.LoadCatalog()
	if err != nil {
		pool.Close()
		t.Fatalf("LoadCatalog: %v", err)
	}
	mods := modules.NewService(pool, catalog)
	eventsSvc := events.NewService(pool)
	obsSvc := NewService(pool, eventsSvc, mods)

	email := fmt.Sprintf("obs-%d@orbit.test", time.Now().UnixNano())
	user, _, err := ident.Register(ctx, email, "Obs User", "password123")
	if err != nil {
		pool.Close()
		t.Fatalf("register: %v", err)
	}
	ws, err := wsSvc.Create(ctx, user.ID, fmt.Sprintf("Obs Test %d", time.Now().UnixNano()))
	if err != nil {
		pool.Close()
		t.Fatalf("create workspace: %v", err)
	}
	if _, err := mods.Install(ctx, user.ID, ws.ID, ModuleID); err != nil {
		pool.Close()
		t.Fatalf("install obs module: %v", err)
	}
	if _, err := mods.Enable(ctx, user.ID, ws.ID, ModuleID); err != nil {
		pool.Close()
		t.Fatalf("enable obs module: %v", err)
	}

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE created_by = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, user.ID)
		pool.Close()
	}

	return &env{
		svc: obsSvc, pool: pool, events: eventsSvc, mods: mods,
		userID: user.ID, wsID: ws.ID, cleanup: cleanup, ctx: ctx,
	}
}

func eventTypes(t *testing.T, e *env) []string {
	t.Helper()
	evts, err := e.events.List(e.ctx, e.wsID, 50)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	out := make([]string, len(evts))
	for i, evt := range evts {
		out[i] = evt.Type
	}
	return out
}

func TestMonitorCRUD(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "", "http://x.test", 60, 200, "", false); err == nil {
		t.Error("empty name accepted")
	}
	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "n", "not-a-url", 60, 200, "", false); err == nil {
		t.Error("bad URL accepted")
	}
	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "n", "http://x.test", 10, 200, "", false); err == nil {
		t.Error("interval below 60s accepted")
	}
	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "n", "http://x.test", 60, 42, "", false); err == nil {
		t.Error("bad expected status accepted")
	}

	m, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "Docs site", "http://example.com/docs", 300, 200, "handbook", true)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	if m.LastStatus != "never" || m.Uptime24h != 100 {
		t.Errorf("fresh monitor = %+v", m)
	}

	items, err := e.svc.ListMonitors(ctx, e.userID, e.wsID)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListMonitors = %v, %v; want 1", items, err)
	}

	// Strangers are rejected.
	if _, err := e.svc.ListMonitors(ctx, "00000000-0000-0000-0000-000000000000", e.wsID); err == nil {
		t.Error("stranger listed monitors")
	}

	enabled := false
	newName := "Docs (paused)"
	updated, err := e.svc.UpdateMonitor(ctx, e.userID, e.wsID, m.ID, &newName, nil, nil, nil, nil, &enabled, nil)
	if err != nil {
		t.Fatalf("UpdateMonitor: %v", err)
	}
	if updated.Enabled || updated.Name != "Docs (paused)" {
		t.Errorf("updated = %+v", updated)
	}

	if err := e.svc.DeleteMonitor(ctx, e.userID, e.wsID, m.ID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	if _, _, _, err := e.svc.GetMonitor(ctx, e.userID, e.wsID, m.ID); err == nil {
		t.Error("deleted monitor still readable")
	}
}

func TestCheckerDownAndRecovered(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	var fail atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer target.Close()

	m, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "Target", target.URL, 60, 200, "", true)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	forceDue := func() {
		if _, err := e.pool.Exec(ctx, `UPDATE monitors SET next_due_at = now() WHERE id = $1`, m.ID); err != nil {
			t.Fatalf("forceDue: %v", err)
		}
	}

	// First pass: healthy, no event. The count is >=1 rather than ==1:
	// the due queue is global, and orphaned monitors from interrupted
	// test runs may also be claimable — this test only owns its own
	// monitor's state, which the assertions below verify.
	forceDue()
	if n, err := e.svc.ProcessDue(ctx); err != nil || n < 1 {
		t.Fatalf("ProcessDue = %d, %v", n, err)
	}
	if got := eventTypes(t, e); len(got) != 0 {
		t.Fatalf("healthy check published %v, want nothing", got)
	}

	// Failure #1: no event yet — the threshold is 2.
	fail.Store(true)
	forceDue()
	e.svc.ProcessDue(ctx)
	if got := eventTypes(t, e); len(got) != 0 {
		t.Fatalf("single blip published %v, want nothing (threshold is 2)", got)
	}

	// Failure #2: monitor.down + open incident.
	forceDue()
	e.svc.ProcessDue(ctx)
	if got := eventTypes(t, e); len(got) != 1 || got[0] != "monitor.down" {
		t.Fatalf("after second failure events = %v, want [monitor.down]", got)
	}
	_, results, incidents, err := e.svc.GetMonitor(ctx, e.userID, e.wsID, m.ID)
	if err != nil {
		t.Fatalf("GetMonitor: %v", err)
	}
	if len(results) != 3 {
		t.Errorf("results = %d, want 3", len(results))
	}
	if len(incidents) != 1 || incidents[0].ResolvedAt != nil {
		t.Errorf("incidents = %+v, want one open", incidents)
	}

	// Continued failure does not re-fire.
	forceDue()
	e.svc.ProcessDue(ctx)
	if got := eventTypes(t, e); len(got) != 1 {
		t.Fatalf("still-down refired: %v", got)
	}

	// Recovery: monitor.recovered + incident resolved. The events list is
	// newest-first: recovered lands above down.
	fail.Store(false)
	forceDue()
	e.svc.ProcessDue(ctx)
	if got := eventTypes(t, e); len(got) != 2 || got[0] != "monitor.recovered" || got[1] != "monitor.down" {
		t.Fatalf("after recovery events = %v, want [monitor.recovered monitor.down] (newest first)", got)
	}
	_, _, incidents, err = e.svc.GetMonitor(ctx, e.userID, e.wsID, m.ID)
	if err != nil {
		t.Fatalf("GetMonitor: %v", err)
	}
	if len(incidents) != 1 || incidents[0].ResolvedAt == nil {
		t.Errorf("incidents = %+v, want one resolved", incidents)
	}

	list, err := e.svc.ListMonitors(ctx, e.userID, e.wsID)
	if err != nil {
		t.Fatalf("ListMonitors: %v", err)
	}
	if list[0].LastStatus != "up" || list[0].ConsecutiveFailures != 0 {
		t.Errorf("final state = %+v", list[0])
	}
	if list[0].Uptime24h != 40 { // 2 of 5 checks passed (healthy, blip, down, still-down, recovery)
		t.Errorf("uptime24h = %v, want 40", list[0].Uptime24h)
	}
}

func TestMonitorDownFiresWorkflow(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	auto := automation.NewService(e.pool)
	runner := automation.NewRunner(e.pool, config.SMTPConfig{}, config.LLMConfig{}, nil)
	runnerCtx, stopRunner := context.WithCancel(ctx)
	go runner.Run(runnerCtx)
	defer stopRunner()

	// The alerting recipe: a monitor.down event flows into a workflow.
	def := automation.Definition{
		Trigger: automation.Trigger{Type: "event", EventType: "monitor.down"},
		Nodes: []automation.Node{{
			ID: "alert", Type: "log",
			Config: automation.NodeConfig{Message: "DOWN: {{payload.name}}"},
		}},
		Edges: []automation.Edge{{From: "trigger", To: "alert"}},
	}
	wf, err := auto.Create(ctx, e.userID, e.wsID, "Alert on down", def)
	if err != nil {
		t.Fatalf("create workflow: %v", err)
	}
	if _, err := auto.Validate(ctx, e.userID, e.wsID, wf.ID); err != nil {
		t.Fatalf("validate workflow: %v", err)
	}

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer target.Close()

	m, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "Payments API", target.URL, 60, 200, "", false)
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	for i := 0; i < 2; i++ {
		if _, err := e.pool.Exec(ctx, `UPDATE monitors SET next_due_at = now() WHERE id = $1`, m.ID); err != nil {
			t.Fatalf("forceDue: %v", err)
		}
		if _, err := e.svc.ProcessDue(ctx); err != nil {
			t.Fatalf("ProcessDue: %v", err)
		}
	}

	// The relay ticks every second; wait for the workflow run to finish.
	deadline := time.Now().Add(20 * time.Second)
	logged := ""
	for time.Now().Before(deadline) {
		runs, err := auto.ListRuns(ctx, e.userID, e.wsID, wf.ID, 10, "")
		if err != nil {
			t.Fatalf("ListRuns: %v", err)
		}
		if len(runs) > 0 && runs[0].Status == "completed" {
			_, steps, err := auto.GetRun(ctx, e.userID, e.wsID, wf.ID, runs[0].ID)
			if err != nil {
				t.Fatalf("GetRun: %v", err)
			}
			if len(steps) > 0 {
				if msg, ok := steps[0].Output["message"].(string); ok {
					logged = msg
				}
			}
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if logged != "DOWN: Payments API" {
		t.Fatalf("workflow alert message = %q, want %q", logged, "DOWN: Payments API")
	}
}

func TestStatusPageLifecycle(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	// Creation is idempotent per workspace.
	p1, err := e.svc.EnsureStatusPage(ctx, e.userID, e.wsID, "Acme status")
	if err != nil {
		t.Fatalf("EnsureStatusPage: %v", err)
	}
	p2, err := e.svc.EnsureStatusPage(ctx, e.userID, e.wsID, "")
	if err != nil {
		t.Fatalf("EnsureStatusPage again: %v", err)
	}
	if p1.Token != p2.Token || p1.Title != "Acme status" {
		t.Errorf("second ensure = %+v, want the same page", p2)
	}

	// Unknown tokens 404 exactly like nonexistent pages.
	if _, err := e.svc.StatusPageData(ctx, "definitely-not-a-token"); err == nil {
		t.Error("unknown token returned data")
	}

	// A down monitor flagged public appears with its incident; a hidden
	// monitor does not appear at all.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer target.Close()
	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "Public API", target.URL, 60, 200, "", true); err != nil {
		t.Fatalf("CreateMonitor public: %v", err)
	}
	if _, err := e.svc.CreateMonitor(ctx, e.userID, e.wsID, "Internal", target.URL, 60, 200, "", false); err != nil {
		t.Fatalf("CreateMonitor hidden: %v", err)
	}

	// Run two failing checks on both (order-independent: create loop).
	for i := 0; i < 2; i++ {
		if _, err := e.pool.Exec(ctx, `UPDATE monitors SET next_due_at = now()`); err != nil {
			t.Fatalf("forceDue all: %v", err)
		}
		if _, err := e.svc.ProcessDue(ctx); err != nil {
			t.Fatalf("ProcessDue: %v", err)
		}
	}

	data, err := e.svc.StatusPageData(ctx, p1.Token)
	if err != nil {
		t.Fatalf("StatusPageData: %v", err)
	}
	if data.Title != "Acme status" {
		t.Errorf("title = %q", data.Title)
	}
	if len(data.Monitors) != 1 || data.Monitors[0].Name != "Public API" || data.Monitors[0].Status != "down" {
		t.Errorf("monitors = %+v, want only Public API down", data.Monitors)
	}
	if len(data.Incidents) != 1 || data.Incidents[0].MonitorName != "Public API" {
		t.Errorf("incidents = %+v, want one Public API incident", data.Incidents)
	}

	// Rename works through the update path.
	p3, err := e.svc.UpdateStatusPageTitle(ctx, e.userID, e.wsID, "Acme systems")
	if err != nil {
		t.Fatalf("UpdateStatusPageTitle: %v", err)
	}
	if p3.Title != "Acme systems" || p3.Token != p1.Token {
		t.Errorf("rename = %+v", p3)
	}
}
