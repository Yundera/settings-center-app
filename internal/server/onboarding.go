package server

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/yundera/settings-center-app/internal/backup"
	"github.com/yundera/settings-center-app/internal/hostverb"
	"github.com/yundera/settings-center-app/internal/onboarding"
)

// ---- onboarding state ----------------------------------------------------------
//
// The slides need two host answers: onboarding.sh status (claimed?) and
// backup.sh status. They are read when the wizard or the Yundera features page
// asks (GET /api/onboarding/status). Nothing is cached in the background: the
// wizard only opens on demand (?onboarding[=account|backup]), and Maison's
// check no longer sends anyone here.

// onbFacts is one reading of the host.
type onbFacts struct {
	status onboarding.Status
	backup backup.Status
}

func (s *Server) gatherOnboarding(ctx context.Context) (*onbFacts, error) {
	f := &onbFacts{}
	var wg sync.WaitGroup
	var bErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		f.backup, bErr = s.backup.Status(ctx)
	}()
	st, err := s.onboard.Status(ctx)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	f.status = st
	if bErr != nil {
		// backup.sh itself failed (not a state it reported): the slide shows
		// backups as unavailable and points to support.
		log.Printf("onboarding: backup status failed: %s", backup.Describe(bErr))
		f.backup = backup.Status{State: backup.Unavailable}
	}
	return f, nil
}

func slides(f *onbFacts) []onboarding.Slide {
	return onboarding.Slides(map[string]bool{
		onboarding.SlideAccount: f.status.Claimed,
		onboarding.SlideBackup:  f.backup.Settled(),
	})
}

type backupView struct {
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Engine  string `json:"engine,omitempty"`
}

func viewBackup(st backup.Status) backupView {
	return backupView{Enabled: st.Enabled, State: st.State, Engine: st.Engine}
}

// ---- routes ----------------------------------------------------------------------

func (s *Server) handleOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	f, err := s.gatherOnboarding(bg(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "host_action_failed", onboarding.Describe(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"claimed":   f.status.Claimed,
		"completed": f.status.Completed,
		"username":  f.status.Username,
		"slides":    slides(f),
		"backup":    viewBackup(f.backup),
		"backupJob": s.backupJobView(),
	})
}

// handleOnboardingCheck is Maison's question on every page load ("should this
// visitor go to the onboarding first?"), over pcs with the
// ONBOARDING_CHECK_TOKEN both containers receive. Contract: Maison
// docs/config.md (onboarding). It is not one of the gate's ALLOWED_PATHS: from
// the Internet it is behind the sign-in like every other /api route.
//
// The answer is always show:false: the owner lands on Maison and finishes
// setup from its notifications, which link to ?onboarding=account|backup. The
// route stays for boxes whose template still configures the check, and reads
// nothing on the host.
func (s *Server) handleOnboardingCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.OnboardingCheckToken == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Onboarding check is not configured on this server"})
		return
	}
	if !hasBearer(r, s.cfg.OnboardingCheckToken) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	url := ""
	if d := s.domain(); d != "" {
		url = "https://admin-" + d + "/"
	}
	writeJSON(w, http.StatusOK, map[string]any{"show": false, "url": url})
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action   string `json:"action"`
		Password string `json:"password"`
		Confirm  bool   `json:"confirm"`
	}
	if !decode(w, r, &body) {
		return
	}
	if _, ok := hostverb.BackupVerbs[body.Action]; !ok {
		writeError(w, http.StatusBadRequest, "unknown_action", "body must include a known { action }")
		return
	}
	pw := ""
	switch body.Action {
	case "init", "recover":
		pw = body.Password
		if err := hostverb.ValidateBackupPassword(pw); err != nil {
			code := "invalid_backup_password"
			if err == hostverb.ErrBackupPasswordShort {
				code = "too_short"
			}
			writeError(w, http.StatusBadRequest, code, err.Error())
			return
		}
	case "reset":
		if !body.Confirm {
			writeError(w, http.StatusBadRequest, "confirm_required", `starting over deletes every backup of this server; send {"confirm": true}`)
			return
		}
	}
	if body.Action == "status" {
		st, err := s.backup.Status(bg(r))
		if err != nil {
			writeError(w, http.StatusInternalServerError, backup.Code(err), backup.Describe(err))
			return
		}
		writeJSON(w, http.StatusOK, viewBackup(st))
		return
	}
	job, ok := s.startBackupJob(body.Action, pw)
	if !ok {
		writeError(w, http.StatusConflict, "backup_busy", "another backup step is still running")
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleBackupJob(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.backupJobView())
}

// ---- backup jobs -------------------------------------------------------------------
//
// Every backup action but status outlasts an HTTP request through the gate
// (init up to 4 min, recover 16, reset ~150 s; hostverb.BackupTimeouts), so
// POST /api/backup starts it here and answers 202; the UI polls
// GET /api/backup/job. One job at a time; the last result stays in RAM until
// the next job starts (a restart forgets it — the slide then simply reads the
// backup state again).

type backupJob struct {
	// Job: idle (none since start), running, done, failed.
	Job       string      `json:"job"`
	Action    string      `json:"action,omitempty"`
	StartedAt *time.Time  `json:"startedAt,omitempty"`
	EndedAt   *time.Time  `json:"endedAt,omitempty"`
	Backup    *backupView `json:"backup,omitempty"`
	Code      string      `json:"code,omitempty"`
	Error     string      `json:"error,omitempty"`
}

type backupJobs struct {
	mu   sync.Mutex
	cur  backupJob
	done chan struct{} // closed when the running job ends; tests wait on it
}

func (s *Server) backupJobView() backupJob {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	if s.jobs.cur.Job == "" {
		return backupJob{Job: "idle"}
	}
	return s.jobs.cur
}

// startBackupJob runs action in the background; false when one already runs.
// The password lives only in the goroutine's closure and the runner's stdin.
func (s *Server) startBackupJob(action, password string) (backupJob, bool) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	if s.jobs.cur.Job == "running" {
		return s.jobs.cur, false
	}
	now := time.Now().UTC()
	s.jobs.cur = backupJob{Job: "running", Action: action, StartedAt: &now}
	done := make(chan struct{})
	s.jobs.done = done
	go func() {
		defer close(done)
		// No request context: the verb's own timeout bounds it.
		st, err := s.backup.Do(context.Background(), action, password)
		end := time.Now().UTC()
		s.jobs.mu.Lock()
		s.jobs.cur.EndedAt = &end
		if err != nil {
			s.jobs.cur.Job, s.jobs.cur.Code, s.jobs.cur.Error = "failed", backup.Code(err), backup.Describe(err)
			log.Printf("backup %s failed: %s", action, s.jobs.cur.Error)
		} else {
			v := viewBackup(st)
			s.jobs.cur.Job, s.jobs.cur.Backup = "done", &v
		}
		s.jobs.mu.Unlock()
	}()
	return s.jobs.cur, true
}
