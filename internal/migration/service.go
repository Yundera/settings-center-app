package migration

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/yundera/settings-center-app/internal/hostrun"
	"github.com/yundera/settings-center-app/internal/hostverb"
	"github.com/yundera/settings-center-app/internal/identity"
)

// Service serves the public order routes (GET /api/migration-order/key, POST
// /api/migration-order/push) and the owner's calls behind the gate.
type Service struct {
	// Keys is the identity receiver's one-time key store: the orchestrator
	// fetches a key from GET /api/identity/key for an order too.
	Keys  *identity.KeyStore
	Trust *identity.Trust
	Run   hostrun.Runner
	Paths func() hostverb.Paths
	// IssuerSetting reads TRUST_ISSUER; OperatorAPI is the fallback base.
	IssuerSetting func() string
	OperatorAPI   string
	// ModeSetting reads PROVIDER_MIGRATION from .pcs.env.
	ModeSetting func() string
	// LogFile is migration-orders.json: every order received and what became
	// of it, which also makes a re-pushed order idempotent.
	LogFile string
	// GrantFile is migration-grants.json: the owner's permissions for
	// migration requests (grant.go).
	GrantFile string
	Now       func() time.Time

	keyLimit, pushLimit, grantLimit *identity.Limiter
	mu                              sync.Mutex // one order handled at a time
	grantMu                         sync.Mutex // migration-grants.json
	keyMu                           sync.Mutex
	key                             string
	keyAt                           time.Time
}

func New(s *Service) *Service {
	s.keyLimit = identity.NewLimiter(30, time.Minute)
	s.pushLimit = identity.NewLimiter(10, time.Minute)
	s.grantLimit = identity.NewLimiter(30, time.Minute)
	if s.Now == nil {
		s.Now = time.Now
	}
	return s
}

func (s *Service) mode() string { return Mode(s.ModeSetting()) }

// ---- host calls ----------------------------------------------------------

// ErrRunning is migration-order.sh's exit 75: a migration is already running.
var ErrRunning = errors.New("a migration is already running on this box")

// ErrNoOrder is exit 3: no order on this box.
var ErrNoOrder = errors.New("no migration order on this box")

func (s *Service) call(ctx context.Context, action, by string, stdin []byte) (string, error) {
	spec, err := hostverb.MigrationOrder(s.Paths(), action, by, stdin)
	if err != nil {
		return "", err
	}
	res, err := s.Run.Run(ctx, spec)
	if err != nil {
		return "", err
	}
	if res == nil {
		return "", nil
	}
	switch res.ExitCode {
	case 0:
		return res.Stdout, nil
	case 75:
		return res.Stdout, ErrRunning
	case 3:
		return res.Stdout, ErrNoOrder
	}
	return res.Stdout, res.Err()
}

// Status is migration-order.sh status: the box's mode, the stored order, the
// run (the mesh status.json) and whether one is going.
type Status struct {
	Mode    string          `json:"mode"`
	Running bool            `json:"running"`
	Order   *StoredOrder    `json:"order"`
	Run     json.RawMessage `json:"run"`
}

// StoredOrder is the host's order file.
type StoredOrder struct {
	Order
	State      string `json:"state"` // pending | started | cancelled
	ReceivedAt int64  `json:"receivedAt"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	StartedBy  string `json:"startedBy,omitempty"`
}

func (s *Service) Status(ctx context.Context) (*Status, error) {
	out, err := s.call(ctx, "status", "", nil)
	if err != nil {
		return nil, err
	}
	var st Status
	if err := hostrun.DecodeJSON(out, &st); err != nil {
		return nil, fmt.Errorf("migration-order.sh status: %w", err)
	}
	return &st, nil
}

// State is what the box answers the orchestrator, and what the owner's page
// shows: started | scheduled | awaiting-approval | cancelled | superseded | none.
func (s *Service) State(st *Status, jti string) string {
	if st.Order == nil {
		return "none"
	}
	if jti != "" && st.Order.Jti != jti {
		return "superseded"
	}
	switch st.Order.State {
	case "started":
		return "started"
	case "cancelled":
		return "cancelled"
	}
	// A granted order runs like one in auto mode: the owner allowed it when
	// they asked for it (grant.go).
	if st.Mode == "approve" && st.Order.Granted == "" {
		return "awaiting-approval"
	}
	return "scheduled"
}

// Start starts the stored order; by is "owner" or "auto".
func (s *Service) Start(ctx context.Context, by string) error {
	return s.start(ctx, by, "started-by-"+by)
}

func (s *Service) start(ctx context.Context, by, event string) error {
	_, err := s.call(ctx, "start", by, nil)
	if err == nil {
		s.record(s.storedJti(ctx), event)
	}
	return err
}

// Cancel withdraws the stored order and stops its run if one is going. The
// owner cancelling a granted order also revokes its grant: Yundera may not
// order the same move again without a new Allow.
func (s *Service) Cancel(ctx context.Context, by string) error {
	var jti, granted string
	if st, err := s.Status(ctx); err == nil && st.Order != nil {
		jti, granted = st.Order.Jti, st.Order.Granted
	}
	_, err := s.call(ctx, "cancel", "", nil)
	if err == nil {
		s.record(jti, "cancelled-by-"+by)
		if by == "owner" && granted != "" && s.revoke(granted) == nil {
			log.Printf("migration: permission %s revoked with the cancelled order", granted)
		}
	}
	return err
}

// Preflight runs migrate.sh preflight against the order's target, from this
// box. Failing checks exit non-zero but still print their JSON, which is the
// answer; only an unreadable answer is an error.
func (s *Service) Preflight(ctx context.Context) (json.RawMessage, error) {
	out, err := s.call(ctx, "preflight", "", nil)
	if errors.Is(err, ErrNoOrder) || errors.Is(err, ErrRunning) {
		return nil, err
	}
	var raw json.RawMessage
	if derr := hostrun.DecodeJSON(out, &raw); derr != nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("migrate.sh preflight: %w", derr)
	}
	return raw, nil
}

func (s *Service) storedJti(ctx context.Context) string {
	st, err := s.Status(ctx)
	if err != nil || st.Order == nil {
		return ""
	}
	return st.Order.Jti
}

// ---- the order log -------------------------------------------------------

// LogEntry is one order received, in migration-orders.json.
type LogEntry struct {
	Jti        string   `json:"jti"`
	Kind       string   `json:"kind"`
	Reason     string   `json:"reason,omitempty"`
	Target     string   `json:"target,omitempty"`
	ReceivedAt string   `json:"receivedAt"`
	Events     []string `json:"events,omitempty"`
}

const maxLog = 50

func (s *Service) readLog() []LogEntry {
	var l []LogEntry
	if raw, err := os.ReadFile(s.LogFile); err == nil {
		_ = json.Unmarshal(raw, &l)
	}
	return l
}

// Log is the order log, newest first.
func (s *Service) Log() []LogEntry {
	l := s.readLog()
	for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
		l[i], l[j] = l[j], l[i]
	}
	return l
}

func (s *Service) seen(jti string) bool {
	for _, e := range s.readLog() {
		if e.Jti == jti {
			return true
		}
	}
	return false
}

func (s *Service) writeLog(l []LogEntry) {
	if len(l) > maxLog {
		l = l[len(l)-maxLog:]
	}
	b, _ := json.Marshal(l)
	tmp := s.LogFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil && os.Rename(tmp, s.LogFile) == nil {
		return
	}
	if err := os.WriteFile(s.LogFile, b, 0o644); err != nil {
		log.Printf("migration: could not write the order log: %v", err)
	}
}

func (s *Service) received(o *Order) {
	l := s.readLog()
	l = append(l, LogEntry{Jti: o.Jti, Kind: o.Kind, Reason: o.Reason, Target: o.Target, ReceivedAt: iso(s.Now())})
	s.writeLog(l)
}

// record appends an event ("started-by-owner", "cancelled-by-yundera" …) to
// the order's log entry.
func (s *Service) record(jti, event string) {
	if jti == "" {
		return
	}
	l := s.readLog()
	for i := range l {
		if l[i].Jti == jti {
			l[i].Events = append(l[i].Events, iso(s.Now())+" "+event)
			s.writeLog(l)
			return
		}
	}
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// ---- public routes -------------------------------------------------------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func errBody(msg string) map[string]string { return map[string]string{"error": msg} }

const keyTTL = 10 * time.Minute

// HandleKey answers {"publicKey"}: this box's migration public key, the one the
// orchestrator installs on the target it allocates. Public on purpose: it is a
// public key, and serving it is what spares Yundera an SSH login on the source.
func (s *Service) HandleKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, errBody("Method not allowed"))
		return
	}
	if !s.keyLimit.Allow() {
		writeJSON(w, http.StatusTooManyRequests, errBody("Too many requests"))
		return
	}
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.key == "" || s.Now().Sub(s.keyAt) > keyTTL {
		out, err := s.call(context.WithoutCancel(r.Context()), "key", "", nil)
		k := lastLine(out)
		if err != nil || !clientKeyRe.MatchString(k) {
			log.Printf("migration: cannot read the migration key: %v", err)
			writeJSON(w, http.StatusInternalServerError, errBody("cannot read the migration key"))
			return
		}
		s.key, s.keyAt = k, s.Now()
	}
	writeJSON(w, http.StatusOK, map[string]string{"publicKey": s.key})
}

// MaxBody bounds a push request.
const MaxBody = 32 * 1024

// PushAnswer is the 200 body of a push.
type PushAnswer struct {
	State string `json:"state"`
	Mode  string `json:"mode"`
	Jti   string `json:"jti"`
}

// HandlePush receives an order. A re-push of an order already received is
// answered with its current state, so the orchestrator may repeat a push whose
// answer it lost.
func (s *Service) HandlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, errBody("Method not allowed"))
		return
	}
	if !s.pushLimit.Allow() {
		writeJSON(w, http.StatusTooManyRequests, errBody("Too many requests"))
		return
	}
	if !s.mu.TryLock() {
		writeJSON(w, http.StatusConflict, errBody("Another order is being handled"))
		return
	}
	defer s.mu.Unlock()

	var body struct {
		JWE any `json:"jwe"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody)).Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errBody("Body exceeded 32kb limit"))
			return
		}
		writeJSON(w, http.StatusBadRequest, errBody("bad jwe"))
		return
	}
	jwe, _ := body.JWE.(string)

	ctx := context.WithoutCancel(r.Context())
	issuer := identity.Issuer(s.IssuerSetting(), s.OperatorAPI)
	cl, err := identity.OpenJWS(ctx, jwe, s.Keys.Take, issuer, func(ctx context.Context, kid string) (*rsa.PublicKey, error) {
		return s.Trust.Key(ctx, issuer, kid)
	}, s.Now(), OrderTyp, OrderAud)
	var o *Order
	if err == nil {
		o, err = parseOrder(cl)
	}
	if err != nil {
		var rej identity.Rejected
		if errors.As(err, &rej) {
			log.Printf("migration: order rejected: %s", rej.Reason)
			msg := rej.Reason
			if len(msg) > 80 {
				msg = msg[:80]
			}
			writeJSON(w, http.StatusBadRequest, errBody(msg))
			return
		}
		log.Printf("migration: order failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, errBody("order failed"))
		return
	}

	addrs, err := identity.HostAddresses(ctx, s.Run)
	if err != nil {
		log.Printf("migration: cannot list host addresses: %v", err)
		writeJSON(w, http.StatusInternalServerError, errBody("order failed"))
		return
	}
	if !addrs[o.Host] {
		writeJSON(w, http.StatusForbidden, errBody("host mismatch"))
		return
	}

	var state string
	if o.Kind == "cancel" {
		state, err = s.applyCancel(ctx, o)
	} else {
		state, err = s.applyStart(ctx, o)
	}
	switch {
	case errors.Is(err, ErrRunning):
		writeJSON(w, http.StatusConflict, errBody("already-running"))
		return
	case err != nil:
		log.Printf("migration: order %s failed: %v", o.Jti, err)
		writeJSON(w, http.StatusInternalServerError, errBody("order failed"))
		return
	}
	log.Printf("migration: order %s (%s, %s): %s", o.Jti, o.Kind, o.Reason, state)
	writeJSON(w, http.StatusOK, PushAnswer{State: state, Mode: s.mode(), Jti: o.Jti})
}

func (s *Service) applyStart(ctx context.Context, o *Order) (string, error) {
	if !s.seen(o.Jti) {
		if s.covers(o) {
			o.Granted = o.GrantRef
		}
		stored, _ := json.Marshal(o)
		if _, err := s.call(ctx, "store", "", stored); err != nil {
			return "", err
		}
		s.received(o)
	}
	st, err := s.Status(ctx)
	if err != nil {
		return "", err
	}
	state := s.State(st, o.Jti)
	// Due now and the box lets Yundera's orders run: start it here rather than
	// at the next nightly window. An order with a notice waits for the
	// self-check's ensure-migration-order.sh, the window owners expect.
	if state == "scheduled" && o.NotBefore <= s.Now().Unix() {
		event := "started-by-auto"
		if st.Mode == "approve" {
			event = "started-by-grant"
		}
		if err := s.start(ctx, "auto", event); err != nil {
			return "", err
		}
		state = "started"
	}
	return state, nil
}

func (s *Service) applyCancel(ctx context.Context, o *Order) (string, error) {
	if !s.seen(o.Jti) {
		s.received(o)
	}
	st, err := s.Status(ctx)
	if err != nil {
		return "", err
	}
	switch s.State(st, o.Cancels) {
	case "none", "superseded":
		return "none", nil
	case "cancelled":
		return "cancelled", nil
	}
	if err := s.Cancel(ctx, "yundera"); err != nil {
		return "", err
	}
	return "cancelled", nil
}
