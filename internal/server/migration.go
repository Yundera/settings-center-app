package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/yundera/settings-center-app/internal/auth"
	"github.com/yundera/settings-center-app/internal/features"
	"github.com/yundera/settings-center-app/internal/health"
	"github.com/yundera/settings-center-app/internal/identity"
	"github.com/yundera/settings-center-app/internal/migration"
)

// Capabilities tell the orchestrator what this admin app can receive, so it
// never sends a box an order the box would not understand (pcs-orchestrator
// parseAdminHealth). Additive: an older admin app simply has none.
//
// migration-grant: this box keeps the owner's permission for a migration
// request (internal/migration/grant.go) and answers
// GET /api/migration-order/grant/<rid>.
var Capabilities = []string{"migration-order", "migration-grant"}

// healthBody is /api/health: the v1 snapshot, plus the capabilities and the
// box's migration mode. The mode is for the orchestrator to know what to show
// and email; it never enforces it (the box does).
type healthBody struct {
	health.Snapshot
	Capabilities      []string `json:"capabilities"`
	ProviderMigration string   `json:"providerMigration"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, healthBody{
		Snapshot:          s.health.Snapshot(),
		Capabilities:      Capabilities,
		ProviderMigration: migration.Mode(s.pcsEnv().Get("PROVIDER_MIGRATION")),
	})
}

// migrationView is GET /api/migration, the owner's Migration page.
type migrationView struct {
	*migration.Status
	// State: started | scheduled | awaiting-approval | cancelled | none.
	State string `json:"state"`
	// Fingerprint is the target host key's SHA256 fingerprint, for the owner
	// to compare with what their new machine reports.
	Fingerprint string               `json:"fingerprint,omitempty"`
	Log         []migration.LogEntry `json:"log"`
	// Grants: the moves the owner allowed when they asked for them.
	Grants []migration.Grant `json:"grants"`
}

func (s *Server) handleMigrationGet(w http.ResponseWriter, r *http.Request) {
	st, err := s.migration.Status(bg(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "host_action_failed", features.Describe(err))
		return
	}
	v := migrationView{Status: st, State: s.migration.State(st, ""), Log: s.migration.Log(), Grants: s.migration.Grants()}
	if st.Order != nil {
		v.Fingerprint = migration.Fingerprint(st.Order.TargetHostKey)
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) migrationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, migration.ErrNoOrder):
		writeError(w, http.StatusNotFound, "no_migration_order", err.Error())
	case errors.Is(err, migration.ErrRunning):
		writeError(w, http.StatusConflict, "migration_running", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "host_action_failed", features.Describe(err))
	}
}

func (s *Server) handleMigrationPreflight(w http.ResponseWriter, r *http.Request) {
	pf, err := s.migration.Preflight(bg(r))
	if err != nil {
		s.migrationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"preflight": pf})
}

func (s *Server) handleMigrationStart(w http.ResponseWriter, r *http.Request) {
	if err := s.migration.Start(bg(r), "owner"); err != nil {
		s.migrationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "started"})
}

func (s *Server) handleMigrationCancel(w http.ResponseWriter, r *http.Request) {
	if err := s.migration.Cancel(bg(r), "owner"); err != nil {
		s.migrationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "cancelled"})
}

// ---- preauthorization: the Allow page (internal/migration/grant.go) ------

// requestView is what the Allow page shows of a verified request.
type requestView struct {
	*migration.Request
	Granted bool `json:"granted"`
}

// verifiedRequest reads {"request": "<jws>"} and verifies it, answering the
// error itself when it fails.
func (s *Server) verifiedRequest(w http.ResponseWriter, r *http.Request) *migration.Request {
	var body struct {
		Request string `json:"request"`
	}
	if !decode(w, r, &body) {
		return nil
	}
	req, err := s.migration.VerifyRequest(bg(r), body.Request)
	var rej identity.Rejected
	switch {
	case err == nil:
		return req
	case errors.Is(err, migration.ErrHostMismatch):
		writeError(w, http.StatusForbidden, "migration_request_other_server", err.Error())
	case errors.As(err, &rej):
		code := "migration_request_invalid"
		if strings.Contains(rej.Reason, `"exp"`) {
			code = "migration_request_expired"
		}
		writeError(w, http.StatusBadRequest, code, rej.Reason)
	default:
		writeError(w, http.StatusInternalServerError, "host_action_failed", features.Describe(err))
	}
	return nil
}

// handleMigrationRequest is POST /api/migration/request: the request the
// dashboard sent the owner here with, verified, for the Allow page to show.
func (s *Server) handleMigrationRequest(w http.ResponseWriter, r *http.Request) {
	req := s.verifiedRequest(w, r)
	if req == nil {
		return
	}
	writeJSON(w, http.StatusOK, requestView{Request: req, Granted: s.migration.Allowed(req)})
}

// handleMigrationGrant is POST /api/migration/grant: the owner presses Allow.
// The answer carries the signed dashboard URL to send the browser back to.
func (s *Server) handleMigrationGrant(w http.ResponseWriter, r *http.Request) {
	req := s.verifiedRequest(w, r)
	if req == nil {
		return
	}
	id, _ := auth.FromContext(r.Context())
	if err := s.migration.Allow(req, id.User); err != nil {
		writeError(w, http.StatusInternalServerError, "host_action_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"returnUrl": req.ReturnURL})
}

// handleMigrationRevoke is POST /api/migration/grant/revoke {"rid"}.
func (s *Server) handleMigrationRevoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Rid string `json:"rid"`
	}
	if !decode(w, r, &body) {
		return
	}
	id, _ := auth.FromContext(r.Context())
	switch err := s.migration.Revoke(bg(r), body.Rid, id.User); {
	case errors.Is(err, migration.ErrNoGrant):
		writeError(w, http.StatusNotFound, "no_migration_grant", err.Error())
	case err != nil:
		s.migrationError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
	}
}
