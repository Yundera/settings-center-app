package server

import (
	"errors"
	"net/http"

	"github.com/yundera/settings-center-app/internal/features"
	"github.com/yundera/settings-center-app/internal/health"
	"github.com/yundera/settings-center-app/internal/migration"
)

// Capabilities tell the orchestrator what this admin app can receive, so it
// never sends a box an order the box would not understand (pcs-orchestrator
// parseAdminHealth). Additive: an older admin app simply has none.
var Capabilities = []string{"migration-order"}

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
}

func (s *Server) handleMigrationGet(w http.ResponseWriter, r *http.Request) {
	st, err := s.migration.Status(bg(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "host_action_failed", features.Describe(err))
		return
	}
	v := migrationView{Status: st, State: s.migration.State(st, ""), Log: s.migration.Log()}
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
