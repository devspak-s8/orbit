// Package files is the File Studio module (orbit.files): uploads and
// attachments for tasks, records, and pages. Storage is content-addressed
// — files are sha256-keyed objects on disk under ORBIT_DATA_DIR — so the
// layout is rsync-friendly and dedupes identical content; an S3 backend can
// slot in behind the same interface later.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-org/orbit/server/internal/events"
	"github.com/orbit-org/orbit/server/internal/modules"
)

// ModuleID is the catalog identifier.
const ModuleID = "orbit.files"

// MaxUploadBytes caps uploads at 25 MB for v1.
const MaxUploadBytes = 25 << 20

var (
	// ErrForbidden is returned for non-members.
	ErrForbidden = errors.New("you are not a member of this workspace")
	// ErrNotFound is returned for missing files.
	ErrNotFound = errors.New("not found")
	// ErrInvalidInput covers validation failures.
	ErrInvalidInput = errors.New("invalid input")
	// ErrTooLarge is returned when an upload exceeds the cap.
	ErrTooLarge = fmt.Errorf("file exceeds the %d MB cap", MaxUploadBytes>>20)
)

// File is one stored upload. Name is display metadata only — the storage
// key is the content hash, never user-controlled.
type File struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Mime      string    `json:"mime"`
	Size      int64     `json:"size"`
	OwnerType string    `json:"ownerType"`
	OwnerID   *string   `json:"ownerId"`
	CreatedBy *string   `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// ownerTypes are the modules files can attach to. Cross-module linking
// happens by convention, not FKs, so modules stay independent.
var ownerTypes = map[string]bool{"workspace": true, "task": true, "record": true, "page": true}

// Service implements the File Studio backend.
type Service struct {
	pool    *pgxpool.Pool
	events  *events.Service
	mods    *modules.Service
	dataDir string
}

func NewService(pool *pgxpool.Pool, events *events.Service, mods *modules.Service, dataDir string) *Service {
	return &Service{pool: pool, events: events, mods: mods, dataDir: dataDir}
}

// Enabled reports whether the module is installed and enabled.
func (s *Service) Enabled(ctx context.Context, workspaceID string) bool {
	return s.mods.IsEnabled(ctx, workspaceID, ModuleID)
}

// Cleanup drops all module data for a workspace on uninstall. Orphaned
// objects whose hash has no remaining rows are unlinked too.
func (s *Service) Cleanup(ctx context.Context, workspaceID string) error {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT sha256 FROM files WHERE workspace_id = $1`, workspaceID)
	if err != nil {
		return fmt.Errorf("cleanup list: %w", err)
	}
	var hashes []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return err
		}
		hashes = append(hashes, h)
	}
	rows.Close()

	if _, err := s.pool.Exec(ctx, `DELETE FROM files WHERE workspace_id = $1`, workspaceID); err != nil {
		return fmt.Errorf("cleanup delete: %w", err)
	}
	for _, h := range hashes {
		s.unlinkIfOrphaned(ctx, h)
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

// Upload stores content for a workspace. The name is display metadata;
// the object is stored under its sha256. Identical content is deduped.
// The file row and the file.uploaded event commit together.
func (s *Service) Upload(ctx context.Context, userID, workspaceID, name, declaredMime, ownerType string, ownerID *string, content io.Reader) (File, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return File{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return File{}, ErrInvalidInput
	}
	if !ownerTypes[ownerType] {
		return File{}, ErrInvalidInput
	}
	if ownerType != "workspace" && ownerID == nil {
		return File{}, ErrInvalidInput
	}

	// Read (capped) and hash in one pass.
	capped := io.LimitReader(content, MaxUploadBytes+1)
	data, err := io.ReadAll(capped)
	if err != nil {
		return File{}, fmt.Errorf("read upload: %w", err)
	}
	if int64(len(data)) > MaxUploadBytes {
		return File{}, ErrTooLarge
	}
	if len(data) == 0 {
		return File{}, ErrInvalidInput
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])

	// The sniffed type wins; a specific declared type only fills in
	// when sniffing is inconclusive.
	mime := sniffMime(data, declaredMime)

	// Persist the object (idempotent — content-addressed).
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		return File{}, fmt.Errorf("create data dir: %w", err)
	}
	objPath := s.objectPath(hash)
	if _, err := os.Stat(objPath); os.IsNotExist(err) {
		if err := os.WriteFile(objPath, data, 0o644); err != nil {
			return File{}, fmt.Errorf("write object: %w", err)
		}
	}

	owner := &ownerID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return File{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var f File
	if err := tx.QueryRow(ctx,
		`INSERT INTO files (workspace_id, name, mime, size, sha256, storage_key, owner_type, owner_id, created_by)
		 VALUES ($1, $2, $3, $4, $5, $5, $6, $7, $8)
		 RETURNING id::text, name, mime, size, owner_type, owner_id::text, created_by::text, created_at`,
		workspaceID, name, mime, int64(len(data)), hash, ownerType, owner, userID,
	).Scan(&f.ID, &f.Name, &f.Mime, &f.Size, &f.OwnerType, &f.OwnerID, &f.CreatedBy, &f.CreatedAt); err != nil {
		return File{}, fmt.Errorf("insert file: %w", err)
	}
	if err := s.events.PublishTx(ctx, tx, events.Event{
		Type:        "file.uploaded",
		WorkspaceID: workspaceID,
		ActorUserID: userID,
		Payload: map[string]any{
			"fileId":    f.ID,
			"name":      f.Name,
			"mime":      f.Mime,
			"ownerType": f.OwnerType,
			"ownerId":   ownerID,
		},
	}); err != nil {
		return File{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return File{}, fmt.Errorf("commit: %w", err)
	}
	f.Size = int64(len(data))
	return f, nil
}

// sniffMime detects content type from the leading bytes (never trusts the
// client blindly); the declared value is honored only when detection says
// octet-stream or plain text but the client declared something specific.
func sniffMime(data []byte, declared string) string {
	detected := http.DetectContentType(data)
	declared = strings.TrimSpace(strings.ToLower(declared))
	switch {
	case detected == "application/octet-stream" && declared != "":
		return declared
	case strings.HasPrefix(detected, "text/plain") && declared != "" && declared != "text/plain":
		return declared
	default:
		return detected
	}
}

// List returns the workspace's files, optionally scoped to an owner.
func (s *Service) List(ctx context.Context, userID, workspaceID, ownerType string, ownerID string) ([]File, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	query := `SELECT id::text, name, mime, size, owner_type, owner_id::text, created_by::text, created_at
		      FROM files WHERE workspace_id = $1`
	args := []any{workspaceID}
	if ownerType != "" || ownerID != "" {
		if !ownerTypes[ownerType] {
			return nil, ErrInvalidInput
		}
		args = append(args, ownerType)
		query += fmt.Sprintf(" AND owner_type = $%d", len(args))
		if ownerID != "" {
			args = append(args, ownerID)
			query += fmt.Sprintf(" AND owner_id = $%d", len(args))
		}
	}
	query += " ORDER BY created_at DESC LIMIT 500"

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	defer rows.Close()
	items := []File{}
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.ID, &f.Name, &f.Mime, &f.Size, &f.OwnerType, &f.OwnerID, &f.CreatedBy, &f.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan file: %w", err)
		}
		items = append(items, f)
	}
	return items, rows.Err()
}

// Open returns the file row and a reader over its content. The workspace
// check is the tenant boundary — a file ID from another workspace is
// not-found to the caller.
func (s *Service) Open(ctx context.Context, userID, workspaceID, fileID string) (File, io.ReadCloser, error) {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return File{}, nil, err
	}
	var f File
	var storageKey string
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, mime, size, owner_type, owner_id::text, created_by::text, created_at, storage_key
		 FROM files WHERE id = $1 AND workspace_id = $2`,
		fileID, workspaceID,
	).Scan(&f.ID, &f.Name, &f.Mime, &f.Size, &f.OwnerType, &f.OwnerID, &f.CreatedBy, &f.CreatedAt, &storageKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, nil, ErrNotFound
	}
	if err != nil {
		return File{}, nil, fmt.Errorf("load file: %w", err)
	}
	fh, err := os.Open(s.objectPath(storageKey))
	if err != nil {
		if os.IsNotExist(err) {
			return File{}, nil, ErrNotFound
		}
		return File{}, nil, fmt.Errorf("open object: %w", err)
	}
	return f, fh, nil
}

// Delete removes a file row. The uploader or a workspace owner may delete;
// the backing object is unlinked only when no rows reference its hash.
func (s *Service) Delete(ctx context.Context, userID, workspaceID, fileID string) error {
	if err := s.requireMember(ctx, userID, workspaceID); err != nil {
		return err
	}
	var storageKey string
	var uploadedBy *string
	err := s.pool.QueryRow(ctx,
		`SELECT storage_key, created_by::text FROM files WHERE id = $1 AND workspace_id = $2`,
		fileID, workspaceID,
	).Scan(&storageKey, &uploadedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load file: %w", err)
	}
	var isOwner bool
	if err := s.pool.QueryRow(ctx,
		`SELECT role = 'owner' FROM memberships WHERE workspace_id = $1 AND user_id = $2`,
		workspaceID, userID,
	).Scan(&isOwner); err != nil {
		return fmt.Errorf("check role: %w", err)
	}
	if !isOwner && (uploadedBy == nil || *uploadedBy != userID) {
		return ErrForbidden
	}

	tag, err := s.pool.Exec(ctx, `DELETE FROM files WHERE id = $1`, fileID)
	if err != nil {
		return fmt.Errorf("delete file: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.unlinkIfOrphaned(ctx, storageKey)
	return nil
}

// objectPath maps a storage key to its disk location. Storage keys are
// always server-generated hex hashes, so user input never reaches the
// filesystem — path traversal is structurally impossible.
func (s *Service) objectPath(storageKey string) string {
	return filepath.Join(s.dataDir, storageKey)
}

// unlinkIfOrphaned removes the object file when the hash has no rows left.
func (s *Service) unlinkIfOrphaned(ctx context.Context, storageKey string) {
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM files WHERE storage_key = $1`, storageKey).Scan(&count); err == nil && count == 0 {
		_ = os.Remove(s.objectPath(storageKey))
	}
}
