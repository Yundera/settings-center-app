package migration

// Preauthorization (pcs-orchestrator doc/provider-migration.md › "Preauthorization
// (grants)"). On a box in approve mode, the owner allows a migration ONCE, when
// they ask for it in the dashboard, instead of pressing Start later:
//
//   1. The orchestrator signs a migration REQUEST (typ pcs-migration-request+jwt):
//      this box's host, a random rid, the reason, a plan name to show, and the
//      dashboard URL to return to. The dashboard sends the owner's browser to
//      /migration/allow?request=<jws>.
//   2. Behind the admin login, the owner presses Allow: this box keeps a GRANT
//      for that rid, bound to its own host address, and sends the browser back.
//   3. The orchestrator asks GET /api/migration-order/grant/<rid> before it
//      allocates anything, and puts the rid in the order as grantRef.
//   4. An order whose grantRef a valid grant covers is stored as granted, and
//      runs like an order in auto mode.
//
// A grant is not used up when its order starts: a run that rolled back may be
// ordered again until the grant expires or the owner revokes it. It is bound to
// the host it was given on, so the copy of this file a migration carries to the
// new machine covers nothing there.

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"

	"github.com/yundera/settings-center-app/internal/identity"
)

const (
	RequestTyp = "pcs-migration-request+jwt"
	RequestAud = "pcs-migration-request"
)

var (
	ridRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	// planNameRe: a plan's display name (from Stripe), shown to the owner as
	// text: any printable text but markup brackets, at most 80 bytes.
	planNameRe = regexp.MustCompile(`^[^\x00-\x1f\x7f<>]{0,80}$`)
)

// Request is a verified migration request.
type Request struct {
	Host      string `json:"-"`
	Rid       string `json:"rid"`
	Reason    string `json:"reason"`
	PlanName  string `json:"planName,omitempty"`
	ReturnURL string `json:"returnUrl"`
	Exp       int64  `json:"exp"`
}

func parseRequest(cl *identity.Claims) (*Request, error) {
	var c struct {
		Host      any    `json:"host"`
		Rid       string `json:"rid"`
		Reason    string `json:"reason"`
		PlanName  string `json:"planName"`
		ReturnURL string `json:"returnUrl"`
	}
	if err := json.Unmarshal(cl.Payload, &c); err != nil {
		return nil, reject("bad claims")
	}
	host, ok := c.Host.(string)
	if !ok || len(host) > 64 || net.ParseIP(host) == nil {
		return nil, reject("bad host")
	}
	if !ridRe.MatchString(c.Rid) {
		return nil, reject("bad rid")
	}
	if !Reasons[c.Reason] {
		return nil, reject("bad reason")
	}
	if !planNameRe.MatchString(c.PlanName) {
		return nil, reject("bad planName")
	}
	if !validReturnURL(c.ReturnURL) {
		return nil, reject("bad returnUrl")
	}
	return &Request{Host: host, Rid: c.Rid, Reason: c.Reason, PlanName: c.PlanName, ReturnURL: c.ReturnURL, Exp: cl.Exp}, nil
}

// returnURLChars: printable ASCII but space, quotes and angle brackets, so the
// URL is safe in an href.
var returnURLChars = regexp.MustCompile(`^[!#-&(-;=?-~]+$`)

// validReturnURL: where the Allow page sends the owner back — an https URL with
// a host and no credentials, at most 2048 bytes. Unlike an order's status URL
// it may carry a fragment: the dashboard routes on it
// (…/dashboard/?planChange=return#/).
func validReturnURL(s string) bool {
	if len(s) > 2048 || !returnURLChars.MatchString(s) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Opaque == ""
}

// Grant is the owner's permission for one migration request.
type Grant struct {
	Rid       string `json:"rid"`
	Host      string `json:"host"`
	Reason    string `json:"reason"`
	PlanName  string `json:"planName,omitempty"`
	Exp       int64  `json:"exp"`
	GrantedAt int64  `json:"grantedAt"`
	GrantedBy string `json:"grantedBy,omitempty"`
	RevokedAt int64  `json:"revokedAt,omitempty"`
}

// Valid: not revoked and not expired. The host is checked by the caller.
func (g Grant) Valid(now int64) bool { return g.RevokedAt == 0 && now < g.Exp }

// ErrHostMismatch: the request is for another box.
var ErrHostMismatch = errors.New("this request is for another server")

// ErrNoGrant: no grant with that rid on this box.
var ErrNoGrant = errors.New("no such migration permission on this server")

// Grants older than this past their expiry or revocation are dropped.
const grantKeep = 30 * 24 * 3600

func (s *Service) readGrants() []Grant {
	var l []Grant
	if raw, err := os.ReadFile(s.GrantFile); err == nil {
		_ = json.Unmarshal(raw, &l)
	}
	return l
}

func (s *Service) writeGrants(l []Grant) error {
	now := s.Now().Unix()
	kept := l[:0]
	for _, g := range l {
		end := g.Exp
		if g.RevokedAt != 0 && g.RevokedAt < end {
			end = g.RevokedAt
		}
		if now-end < grantKeep {
			kept = append(kept, g)
		}
	}
	b, _ := json.Marshal(kept)
	tmp := s.GrantFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.GrantFile)
}

// Grants lists this box's grants, newest first.
func (s *Service) Grants() []Grant {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	l := s.readGrants()
	if l == nil {
		l = []Grant{}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].GrantedAt > l[j].GrantedAt })
	return l
}

// validGrant is the valid grant for rid given on host, or nil.
func (s *Service) validGrant(rid, host string) *Grant {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	now := s.Now().Unix()
	for _, g := range s.readGrants() {
		if g.Rid == rid && g.Host == host && g.Valid(now) {
			return &g
		}
	}
	return nil
}

// covers: the order follows a request the owner allowed on this host.
func (s *Service) covers(o *Order) bool {
	return o.GrantRef != "" && s.validGrant(o.GrantRef, o.Host) != nil
}

// VerifyRequest checks a request's signature and that it is for this box.
func (s *Service) VerifyRequest(ctx context.Context, compact string) (*Request, error) {
	issuer := identity.Issuer(s.IssuerSetting(), s.OperatorAPI)
	cl, err := identity.VerifyJWS(ctx, compact, issuer, func(ctx context.Context, kid string) (*rsa.PublicKey, error) {
		return s.Trust.Key(ctx, issuer, kid)
	}, s.Now(), RequestTyp, RequestAud)
	if err != nil {
		return nil, err
	}
	req, err := parseRequest(cl)
	if err != nil {
		return nil, err
	}
	addrs, err := identity.HostAddresses(ctx, s.Run)
	if err != nil {
		return nil, err
	}
	if !addrs[req.Host] {
		return nil, ErrHostMismatch
	}
	return req, nil
}

// Allowed: a valid grant for this request already exists here.
func (s *Service) Allowed(req *Request) bool { return s.validGrant(req.Rid, req.Host) != nil }

// Allow keeps the owner's grant for a verified request. Allowing the same
// request again is a no-op; allowing one the owner had revoked grants it anew.
func (s *Service) Allow(req *Request, by string) error {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	now := s.Now().Unix()
	l := s.readGrants()
	for i := range l {
		if l[i].Rid != req.Rid || l[i].Host != req.Host {
			continue
		}
		if l[i].Valid(now) {
			return nil
		}
		l = append(l[:i], l[i+1:]...)
		break
	}
	l = append(l, Grant{Rid: req.Rid, Host: req.Host, Reason: req.Reason, PlanName: req.PlanName, Exp: req.Exp, GrantedAt: now, GrantedBy: by})
	if err := s.writeGrants(l); err != nil {
		return err
	}
	log.Printf("migration: request %s (%s) allowed by %s", req.Rid, req.Reason, by)
	return nil
}

// Revoke withdraws a grant. A stored order it covered that has not started is
// cancelled with it: the owner no longer allows the move.
func (s *Service) Revoke(ctx context.Context, rid, by string) error {
	if err := s.revoke(rid); err != nil {
		return err
	}
	log.Printf("migration: permission %s revoked by %s", rid, by)
	st, err := s.Status(ctx)
	if err != nil || st.Order == nil || st.Order.Granted != rid || st.Order.State != "pending" {
		return nil
	}
	return s.Cancel(ctx, by)
}

func (s *Service) revoke(rid string) error {
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	now := s.Now().Unix()
	l := s.readGrants()
	found := false
	for i := range l {
		if l[i].Rid == rid && l[i].RevokedAt == 0 {
			l[i].RevokedAt = now
			found = true
		}
	}
	if !found {
		return ErrNoGrant
	}
	return s.writeGrants(l)
}

// HandleGrantState answers GET /api/migration-order/grant/<rid> with
// {"state":"valid"|"none"}: whether the owner allowed that request on this
// box. Public, like the key: the rid is random and the answer says nothing
// else. The orchestrator reads it before it allocates a new machine.
func (s *Service) HandleGrantState(w http.ResponseWriter, r *http.Request, rid string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, errBody("Method not allowed"))
		return
	}
	if !s.grantLimit.Allow() {
		writeJSON(w, http.StatusTooManyRequests, errBody("Too many requests"))
		return
	}
	if !ridRe.MatchString(rid) {
		writeJSON(w, http.StatusBadRequest, errBody("bad rid"))
		return
	}
	addrs, err := identity.HostAddresses(context.WithoutCancel(r.Context()), s.Run)
	if err != nil {
		log.Printf("migration: cannot list host addresses: %v", err)
		writeJSON(w, http.StatusInternalServerError, errBody("grant check failed"))
		return
	}
	state := "none"
	for host := range addrs {
		if s.validGrant(rid, host) != nil {
			state = "valid"
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": state})
}
