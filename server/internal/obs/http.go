// HTTP surface for the Observability module: workspace-scoped monitor
// CRUD behind the module gate, and the public status page on a secret
// token (ADR-0005: unknown tokens 404 identically to missing ones).
package obs

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/orbit-org/orbit/server/internal/apijson"
	"github.com/orbit-org/orbit/server/internal/identity"
)

// Handlers wires the module's workspace routes onto the versioned mux.
func (s *Service) Handlers(api *http.ServeMux) {
	api.HandleFunc("GET /v1/workspaces/{id}/monitors", s.handleList)
	api.HandleFunc("POST /v1/workspaces/{id}/monitors", s.handleCreate)
	api.HandleFunc("GET /v1/workspaces/{id}/monitors/{mid}", s.handleGet)
	api.HandleFunc("PATCH /v1/workspaces/{id}/monitors/{mid}", s.handleUpdate)
	api.HandleFunc("DELETE /v1/workspaces/{id}/monitors/{mid}", s.handleDelete)
	api.HandleFunc("GET /v1/workspaces/{id}/status-page", s.handleStatusPageGet)
	api.HandleFunc("PATCH /v1/workspaces/{id}/status-page", s.handleStatusPageUpdate)
}

// PublicHandlers wires the unauthenticated status-page data route onto the
// root mux. The secret is the token in the path.
func (s *Service) PublicHandlers(root *http.ServeMux) {
	root.HandleFunc("GET /status-pages/{token}", s.handleStatusPageData)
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

func writeObsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		apijson.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrNotFound):
		apijson.WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidInput):
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		apijson.WriteError(w, http.StatusInternalServerError, "internal", "an internal error occurred")
	}
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	items, err := s.ListMonitors(r.Context(), userID, wsID)
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"monitors": items})
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	var req struct {
		Name              string `json:"name"`
		URL               string `json:"url"`
		IntervalSec       int    `json:"intervalSec"`
		ExpectedStatus    int    `json:"expectedStatus"`
		ExpectedSubstring string `json:"expectedSubstring"`
		ShowOnStatusPage  bool   `json:"showOnStatusPage"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}
	// Omitted fields get sane defaults rather than failing validation.
	if req.ExpectedStatus == 0 {
		req.ExpectedStatus = 200
	}
	if req.IntervalSec == 0 {
		req.IntervalSec = 300
	}
	m, err := s.CreateMonitor(r.Context(), userID, wsID, req.Name, req.URL,
		req.IntervalSec, req.ExpectedStatus, req.ExpectedSubstring, req.ShowOnStatusPage)
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusCreated, map[string]any{"monitor": m})
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	m, results, incidents, err := s.GetMonitor(r.Context(), userID, wsID, r.PathValue("mid"))
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{
		"monitor": m, "results": results, "incidents": incidents,
	})
}

func (s *Service) handleUpdate(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	var req struct {
		Name               *string `json:"name"`
		URL                *string `json:"url"`
		IntervalSec        *int    `json:"intervalSec"`
		ExpectedStatus     *int    `json:"expectedStatus"`
		ExpectedSubstring *string `json:"expectedSubstring"`
		Enabled            *bool   `json:"enabled"`
		ShowOnStatusPage   *bool   `json:"showOnStatusPage"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}
	m, err := s.UpdateMonitor(r.Context(), userID, wsID, r.PathValue("mid"),
		req.Name, req.URL, req.IntervalSec, req.ExpectedStatus, req.ExpectedSubstring,
		req.Enabled, req.ShowOnStatusPage)
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"monitor": m})
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	if err := s.DeleteMonitor(r.Context(), userID, wsID, r.PathValue("mid")); err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleStatusPageGet returns the workspace's status page registration,
// creating it on first use.
func (s *Service) handleStatusPageGet(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	p, err := s.EnsureStatusPage(r.Context(), userID, wsID, "")
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"statusPage": p})
}

// handleStatusPageUpdate renames the status page.
func (s *Service) handleStatusPageUpdate(w http.ResponseWriter, r *http.Request) {
	userID, wsID, ok := s.gate(w, r)
	if !ok {
		return
	}
	var req struct {
		Title string `json:"title"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apijson.WriteError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}
	p, err := s.UpdateStatusPageTitle(r.Context(), userID, wsID, req.Title)
	if err != nil {
		writeObsError(w, err)
		return
	}
	apijson.WriteJSON(w, http.StatusOK, map[string]any{"statusPage": p})
}

// handleStatusPageData is the public route: unknown tokens 404 exactly
// like nonexistent ones — no existence leak.
func (s *Service) handleStatusPageData(w http.ResponseWriter, r *http.Request) {
	data, err := s.StatusPageData(r.Context(), r.PathValue("token"))
	if err != nil {
		apijson.WriteError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	apijson.WriteJSON(w, http.StatusOK, data)
}
