package files

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	ws      *workspaces.Service
	userID  string
	wsID    string
	dataDir string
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
	dataDir := t.TempDir()
	svc := NewService(pool, eventsSvc, mods, dataDir)

	email := fmt.Sprintf("files-%d@orbit.test", time.Now().UnixNano())
	user, _, err := ident.Register(ctx, email, "Files User", "password123")
	if err != nil {
		pool.Close()
		t.Fatalf("register: %v", err)
	}
	ws, err := wsSvc.Create(ctx, user.ID, fmt.Sprintf("Files Test %d", time.Now().UnixNano()))
	if err != nil {
		pool.Close()
		t.Fatalf("create workspace: %v", err)
	}
	if _, err := mods.Install(ctx, user.ID, ws.ID, ModuleID); err != nil {
		pool.Close()
		t.Fatalf("install files module: %v", err)
	}
	if _, err := mods.Enable(ctx, user.ID, ws.ID, ModuleID); err != nil {
		pool.Close()
		t.Fatalf("enable files module: %v", err)
	}

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE created_by = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id = $1`, user.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, user.ID)
		pool.Close()
	}

	return &env{
		svc: svc, pool: pool, events: eventsSvc, ws: wsSvc, userID: user.ID, wsID: ws.ID,
		dataDir: dataDir, cleanup: cleanup, ctx: ctx,
	}
}

// pngMagic is a minimal valid PNG header — DetectContentType must call it
// image/png regardless of what the client declared.
var pngMagic = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0}

func TestUploadRoundTripAndSniffing(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	f, err := e.svc.Upload(ctx, e.userID, e.wsID, "diagram.png", "application/x-msdownload", "workspace", nil, bytes.NewReader(pngMagic))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if f.Mime != "image/png" {
		t.Errorf("mime = %q, want sniffed image/png (client's lie rejected)", f.Mime)
	}
	if f.Name != "diagram.png" || f.OwnerType != "workspace" {
		t.Errorf("file = %+v", f)
	}

	// Download is byte-identical.
	_, content, err := e.svc.Open(ctx, e.userID, e.wsID, f.ID)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer content.Close()
	got := make([]byte, len(pngMagic))
	if _, err := content.Read(got); err != nil && err.Error() != "EOF" {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, pngMagic) {
		t.Errorf("round-trip mismatch: %x", got)
	}

	// The object exists on disk under its hash, not the filename.
	if _, err := os.Stat(filepath.Join(e.dataDir, f.ID)); !os.IsNotExist(err) {
		t.Error("object stored under the file ID — must be content-hashed")
	}

	// file.uploaded event fired transactionally.
	evts, err := e.events.List(ctx, e.wsID, 10)
	if err != nil || len(evts) != 1 || evts[0].Type != "file.uploaded" {
		t.Fatalf("events = %+v, %v; want one file.uploaded", evts, err)
	}
}

func TestUploadDedupAndCap(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	content := bytes.Repeat([]byte("orbit"), 1000)
	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "a.txt", "", "workspace", nil, bytes.NewReader(content)); err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "b.txt", "", "workspace", nil, bytes.NewReader(content)); err != nil {
		t.Fatalf("second upload: %v", err)
	}
	// One object on disk, two rows.
	entries, _ := os.ReadDir(e.dataDir)
	if len(entries) != 1 {
		t.Errorf("objects on disk = %d, want 1 (content-addressed dedup)", len(entries))
	}
	items, err := e.svc.List(ctx, e.userID, e.wsID, "", "")
	if err != nil || len(items) != 2 {
		t.Fatalf("rows = %d, %v; want 2", len(items), err)
	}

	// The cap rejects oversized uploads.
	big := bytes.Repeat([]byte("x"), MaxUploadBytes+1)
	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "big.bin", "", "workspace", nil, bytes.NewReader(big)); err != ErrTooLarge {
		t.Errorf("oversized upload err = %v, want ErrTooLarge", err)
	}

	// Empty uploads are rejected.
	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "empty.txt", "", "workspace", nil, strings.NewReader("")); err == nil {
		t.Error("empty upload accepted")
	}
}

func TestAttachmentsAndTenantBoundary(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	taskID := "00000000-0000-0000-0000-00000000abcd"
	f, err := e.svc.Upload(ctx, e.userID, e.wsID, "invoice.pdf", "application/pdf", "task", &taskID, strings.NewReader("%PDF-1.4 test"))
	if err != nil {
		t.Fatalf("upload attached: %v", err)
	}

	// Owner-scoped listing finds it; the unscoped list sees everything.
	attached, err := e.svc.List(ctx, e.userID, e.wsID, "task", taskID)
	if err != nil || len(attached) != 1 || attached[0].ID != f.ID {
		t.Fatalf("task attachments = %+v, %v", attached, err)
	}
	other, err := e.svc.List(ctx, e.userID, e.wsID, "task", "00000000-0000-0000-0000-00000000eeee")
	if err != nil || len(other) != 0 {
		t.Errorf("other task attachments = %+v, %v; want none", other, err)
	}

	// Attachments require an owner ID.
	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "x", "", "record", nil, strings.NewReader("x")); err == nil {
		t.Error("attached owner_type without owner_id accepted")
	}

	// A stranger is forbidden everywhere.
	stranger := "00000000-0000-0000-0000-000000000000"
	if _, err := e.svc.List(ctx, stranger, e.wsID, "", ""); err != ErrForbidden {
		t.Errorf("stranger list err = %v, want ErrForbidden", err)
	}
	if _, _, err := e.svc.Open(ctx, stranger, e.wsID, f.ID); err != ErrForbidden {
		t.Errorf("stranger open err = %v, want ErrForbidden", err)
	}

	// A different workspace the user belongs to sees the file as
	// not-found (the tenant boundary lives in the SQL WHERE clause).
	otherWS, err := e.ws.Create(ctx, e.userID, fmt.Sprintf("Boundary %d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("create second workspace: %v", err)
	}
	if _, _, err := e.svc.Open(ctx, e.userID, otherWS.ID, f.ID); err != ErrNotFound {
		t.Errorf("cross-workspace open err = %v, want ErrNotFound", err)
	}
}

func TestDeletePermissionsAndOrphanCleanup(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	f, err := e.svc.Upload(ctx, e.userID, e.wsID, "note.md", "", "workspace", nil, strings.NewReader("# hello"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	entries, _ := os.ReadDir(e.dataDir)
	if len(entries) != 1 {
		t.Fatalf("expected 1 object, got %d", len(entries))
	}
	objPath := filepath.Join(e.dataDir, entries[0].Name())

	// The uploader can delete; the object is unlinked when orphaned.
	if err := e.svc.Delete(ctx, e.userID, e.wsID, f.ID); err != nil {
		t.Fatalf("delete by uploader: %v", err)
	}
	if _, err := os.Stat(objPath); !os.IsNotExist(err) {
		t.Error("orphaned object not removed from disk")
	}
	if _, _, err := e.svc.Open(ctx, e.userID, e.wsID, f.ID); err != ErrNotFound {
		t.Errorf("deleted file open err = %v, want ErrNotFound", err)
	}
}

func TestFileUploadFiresWorkflow(t *testing.T) {
	e := setup(t)
	defer e.cleanup()
	ctx := context.Background()

	auto := automation.NewService(e.pool)
	runner := automation.NewRunner(e.pool, config.SMTPConfig{}, config.LLMConfig{}, nil)
	runnerCtx, stopRunner := context.WithCancel(ctx)
	go runner.Run(runnerCtx)
	defer stopRunner()

	def := automation.Definition{
		Trigger: automation.Trigger{Type: "event", EventType: "file.uploaded"},
		Nodes: []automation.Node{{
			ID: "log", Type: "log",
			Config: automation.NodeConfig{Message: "new file: {{payload.name}}"},
		}},
		Edges: []automation.Edge{{From: "trigger", To: "log"}},
	}
	wf, err := auto.Create(ctx, e.userID, e.wsID, "On upload", def)
	if err != nil {
		t.Fatalf("create workflow: %v", err)
	}
	if _, err := auto.Validate(ctx, e.userID, e.wsID, wf.ID); err != nil {
		t.Fatalf("validate: %v", err)
	}

	if _, err := e.svc.Upload(ctx, e.userID, e.wsID, "spec.md", "text/markdown", "workspace", nil, strings.NewReader("# spec")); err != nil {
		t.Fatalf("upload: %v", err)
	}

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
	if logged != "new file: spec.md" {
		t.Fatalf("workflow message = %q, want %q", logged, "new file: spec.md")
	}
}
