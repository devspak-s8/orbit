// HTTP surface for the File Studio: multipart upload, streaming download,
// list, delete. All routes are workspace-scoped behind the membership +
// module gates (same pattern as observability).
package files

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/orbit-org/orbit/server/internal/apijson"
	"github.com/orbit-org/orbit/server/internal/identity"
)

// Handlers wires the module's workspace routes onto the versioned mux.
func (s *Service) Handlers(api *http.ServeMux) {
	api.HandleFunc("GET /v1/workspaces/{id}/files", s.handleList)
	api.HandleFunc("POST /v1/workspaces/{id}/files", s.handleUpload)
	api.HandleFunc("GET /v1/workspaces/{id}/files/{fid}/download", s.handleDownload)
	api.HandleFunc("DELETE /v1/workspaces/{id}/files/{fid}", s.handleDelete)
}

// gate checks the session, membership, and module state.
func (s *Service) gate(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	user, ok := identity.UserFromContext(r.Context())
	if !ok {
		apijson.WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return "", "", false
	}
	wsID := r.PathValue("id")
	if err := s.requireMember(r.Context(), user.ID, wsID); err != nil {
		apijson.WriteError(w, http.StatusNotFound, "not_found", "not found")
		return "", "", false
	}
	if !s.Enabled(r.Context(), wsID) {
		apijson.WriteError(w, http.StatusNotFound, "not_found", "module not enabled in this workspace")
		return "", "", false
	}
	return user.ID, wsID, true
}

func writeFilesError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		apijson.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrNotFound):
		apijson.WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, ErrTooLarge):
		apijson.WriteError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	default:
		apijson.WriteError(w, http.StatusInternalServerError, "internal", "an internal error occurred")
	}
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	items, err := s.List(r.Context(), userID, wsID,
		r.URL.Query().Get("ownerType"), r.URL.Query().Get("ownerId"))
	if err != nil {
		writeFilesError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"files": items})
}

// handleUpload accepts multipart/form-data: the `file` part plus optional
// `ownerType` / `ownerId` fields. The body is capped above the service's
// own limit so oversized uploads fail fast.
func (s *Service) handleUpload(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxUploadBytes+(64<<10))
	if err := r.ParseMultipartForm(64 << 10); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeFilesError(w, ErrTooLarge)
			return
		}
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "expected multipart form data within the size cap")
		return
	}
	headers := r.MultipartForm.File["file"]
	if len(headers) == 0 {
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "a file part is required")
		return
	}
	header := headers[0]
	src, err := header.Open()
	if err != nil {
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "could not read the file part")
		return
	}
	defer src.Close()

	ownerType := formValue(r, "ownerType")
	ownerID := formValue(r, "ownerId")
	var ownerIDPtr *string
	if ownerID != "" {
		ownerIDPtr = &ownerID
	}
	if ownerType == "" {
		ownerType = "workspace"
	}

	f, err := s.Upload(r.Context(), userID, wsID, header.Filename, header.Header.Get("Content-Type"), ownerType, ownerIDPtr, src)
	if err != nil {
		writeFilesError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusCreated, map[string]any{"file": f})
}

// handleDownload streams the stored object with its original filename in
// the Content-Disposition. The workspace is the tenant boundary: another
// workspace's file ID is simply not found.
func (s *Service) handleDownload(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	f, content, err := s.Open(r.Context(), userID, wsID, r.PathValue("fid"))
	if err != nil {
		writeFilesError(w, err)
		return
	}
	defer content.Close()

	w.Header().Set("Content-Type", f.Mime)
	w.Header().Set("Content-Disposition", `attachment; filename="`+sanitizeFilename(f.Name)+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(nil)
	buf := make([]byte, 32<<10)
	for {
		n, err := content.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// formValue reads one trimmed form field; absent fields are empty strings
// (indexing the map directly panics when the field was never sent — the
// browser pass caught exactly that).
func formValue(r *http.Request, key string) string {
	if vals := r.MultipartForm.Value[key]; len(vals) > 0 {
		return strings.TrimSpace(vals[0])
	}
	return ""
}

// sanitizeFilename strips control characters and quotes from the display
// name — defense in depth for the Content-Disposition header.
func sanitizeFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, name)
	if name == "" {
		name = "download"
	}
	return name
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	if err := s.Delete(r.Context(), userID, wsID, r.PathValue("fid")); err != nil {
		writeFilesError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}
