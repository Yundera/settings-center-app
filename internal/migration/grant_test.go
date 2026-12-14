package migration

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/yundera/settings-center-app/internal/identity"
)

const testRid = "rid-0123456789abcdef"

// signer mints compact RS256 JWSs the way the orchestrator's
// signMigrationRequest does (header typ + kid; iss, aud, iat, exp).
type signer struct {
	key    *rsa.PrivateKey
	issuer string
	now    int64
}

func newSigner(t *testing.T, s *Service, f fixture) *signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s.Trust.Pin(f.Issuer, "req-1", &k.PublicKey)
	return &signer{key: k, issuer: f.Issuer, now: f.Now}
}

func (g *signer) sign(t *testing.T, typ, aud string, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	c := map[string]any{"iss": g.issuer, "aud": aud, "iat": g.now, "exp": g.now + 7*24*3600}
	for k, v := range claims {
		c[k] = v
	}
	in := enc(map[string]string{"alg": "RS256", "typ": typ, "kid": "req-1"}) + "." + enc(c)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (g *signer) request(t *testing.T, over map[string]any) string {
	c := map[string]any{
		"host": "203.0.113.7", "rid": testRid, "reason": "plan-change", "planName": "VPS 20",
		"returnUrl": "https://app.nasselle.com/dashboard/?planChange=return",
	}
	for k, v := range over {
		c[k] = v
	}
	return g.sign(t, RequestTyp, RequestAud, c)
}

func withGrantFile(t *testing.T, s *Service) {
	s.GrantFile = t.TempDir() + "/migration-grants.json"
}

// grantedOrder is an order that follows request testRid.
func grantedOrder(f fixture, notBefore int64) *Order {
	return &Order{
		Host: f.Host, Jti: "order-grant-0001", Kind: "start", Reason: "plan-change",
		Target: "migration@203.0.113.9", TargetHostKey: f.HostKey,
		StatusURL: "https://issuer.test/service/pcs/migration-callback?token=abc", NotBefore: notBefore,
		GrantRef: testRid,
	}
}

func grantState(s *Service, rid string) string {
	w := httptest.NewRecorder()
	s.HandleGrantState(w, httptest.NewRequest(http.MethodGet, "/api/migration-order/grant/"+rid, nil), rid)
	var a struct{ State string }
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return a.State
}

func TestAllowedRequestStartsInApproveMode(t *testing.T) {
	f := load(t)
	h := &fakeHost{addrs: addrs, mode: "approve"}
	s := newService(t, f, h)
	withGrantFile(t, s)
	g := newSigner(t, s, f)
	ctx := context.Background()

	if st := grantState(s, testRid); st != "none" {
		t.Fatalf("before allow: %s", st)
	}
	req, err := s.VerifyRequest(ctx, g.request(t, nil))
	if err != nil || req.Rid != testRid || req.PlanName != "VPS 20" || s.Allowed(req) {
		t.Fatalf("verify: %+v %v", req, err)
	}
	if err := s.Allow(req, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := s.Allow(req, "owner"); err != nil || len(s.Grants()) != 1 {
		t.Fatalf("allow twice: %v %+v", err, s.Grants())
	}
	if st := grantState(s, testRid); st != "valid" {
		t.Fatalf("after allow: %s", st)
	}
	if st := grantState(s, "rid-unknown-000000000"); st != "none" {
		t.Fatalf("unknown rid: %s", st)
	}

	state, err := s.applyStart(ctx, grantedOrder(f, 0))
	if err != nil || state != "started" || !h.running || h.order["granted"] != testRid {
		t.Fatalf("granted order: %s %v running=%v order=%v", state, err, h.running, h.order)
	}
	if l := s.Log(); len(l) != 1 || !strings.HasSuffix(l[0].Events[0], "started-by-grant") {
		t.Fatalf("log %+v", l)
	}
}

func TestUncoveredOrdersWaitForTheOwner(t *testing.T) {
	f := load(t)
	ctx := context.Background()
	cases := map[string]func(t *testing.T, s *Service, g *signer){
		"no grant": func(t *testing.T, s *Service, g *signer) {},
		"revoked": func(t *testing.T, s *Service, g *signer) {
			req, _ := s.VerifyRequest(ctx, g.request(t, nil))
			_ = s.Allow(req, "owner")
			if err := s.Revoke(ctx, testRid, "owner"); err != nil {
				t.Fatal(err)
			}
		},
		"expired": func(t *testing.T, s *Service, g *signer) {
			_ = s.Allow(&Request{Host: f.Host, Rid: testRid, Reason: "plan-change", ReturnURL: "https://x.test/", Exp: f.Now}, "owner")
		},
		"other host": func(t *testing.T, s *Service, g *signer) {
			_ = s.Allow(&Request{Host: "198.51.100.1", Rid: testRid, Reason: "plan-change", ReturnURL: "https://x.test/", Exp: f.Now + 3600}, "owner")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{addrs: addrs, mode: "approve"}
			s := newService(t, f, h)
			withGrantFile(t, s)
			setup(t, s, newSigner(t, s, f))
			state, err := s.applyStart(ctx, grantedOrder(f, 0))
			if err != nil || state != "awaiting-approval" || h.running || h.order["granted"] != nil {
				t.Fatalf("%s: %s %v running=%v order=%v", name, state, err, h.running, h.order)
			}
		})
	}
}

func TestRevokeAndCancel(t *testing.T) {
	f := load(t)
	ctx := context.Background()
	h := &fakeHost{addrs: addrs, mode: "approve"}
	s := newService(t, f, h)
	withGrantFile(t, s)
	g := newSigner(t, s, f)
	req, _ := s.VerifyRequest(ctx, g.request(t, nil))
	_ = s.Allow(req, "owner")

	// A granted order with a notice waits for the night, scheduled.
	if state, err := s.applyStart(ctx, grantedOrder(f, f.Now+48*3600)); err != nil || state != "scheduled" || h.running {
		t.Fatalf("notice: %s %v", state, err)
	}
	// Revoking the grant cancels the order it covered.
	if err := s.Revoke(ctx, testRid, "owner"); err != nil || h.order["state"] != "cancelled" {
		t.Fatalf("revoke: %v %v", err, h.order)
	}
	if err := s.Revoke(ctx, testRid, "owner"); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("revoke twice: %v", err)
	}

	// The owner cancelling a granted order revokes its grant.
	h2 := &fakeHost{addrs: addrs, mode: "approve"}
	s2 := newService(t, f, h2)
	withGrantFile(t, s2)
	g2 := newSigner(t, s2, f)
	req2, _ := s2.VerifyRequest(ctx, g2.request(t, nil))
	_ = s2.Allow(req2, "owner")
	if _, err := s2.applyStart(ctx, grantedOrder(f, f.Now+48*3600)); err != nil {
		t.Fatal(err)
	}
	if err := s2.Cancel(ctx, "owner"); err != nil || grantState(s2, testRid) != "none" {
		t.Fatalf("cancel: %v %s", err, grantState(s2, testRid))
	}
}

func TestRequestRefusals(t *testing.T) {
	f := load(t)
	s := newService(t, f, &fakeHost{addrs: addrs, mode: "approve"})
	withGrantFile(t, s)
	g := newSigner(t, s, f)
	ctx := context.Background()
	order := g.sign(t, OrderTyp, OrderAud, map[string]any{"host": f.Host, "rid": testRid, "reason": "plan-change", "returnUrl": "https://x.test/"})
	cases := map[string]struct {
		jws  string
		want string
	}{
		"other host":      {g.request(t, map[string]any{"host": "198.51.100.1"}), "another server"},
		"an order":        {order, "typ"},
		"wrong aud":       {g.sign(t, RequestTyp, OrderAud, map[string]any{"host": f.Host, "rid": testRid, "reason": "plan-change", "returnUrl": "https://x.test/"}), "aud"},
		"http returnUrl":  {g.request(t, map[string]any{"returnUrl": "http://app.nasselle.com/"}), "bad returnUrl"},
		"script planName": {g.request(t, map[string]any{"planName": "<script>"}), "bad planName"},
		"short rid":       {g.request(t, map[string]any{"rid": "abc"}), "bad rid"},
		"bad reason":      {g.request(t, map[string]any{"reason": "because"}), "bad reason"},
		"expired":         {g.request(t, map[string]any{"exp": f.Now - 1}), "exp"},
		"garbage":         {"x.y.z", "malformed"},
	}
	for name, c := range cases {
		_, err := s.VerifyRequest(ctx, c.jws)
		var rej identity.Rejected
		msg := ""
		if errors.As(err, &rej) {
			msg = rej.Reason
		} else if err != nil {
			msg = err.Error()
		}
		if err == nil || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
}

func TestGrantsPruned(t *testing.T) {
	f := load(t)
	s := newService(t, f, &fakeHost{addrs: addrs})
	withGrantFile(t, s)
	now := s.Now().Unix()
	_ = s.Allow(&Request{Host: f.Host, Rid: "rid-old-000000000000", Reason: "plan-change", ReturnURL: "https://x.test/", Exp: now - grantKeep - 10}, "owner")
	_ = s.Allow(&Request{Host: f.Host, Rid: "rid-new-000000000000", Reason: "plan-change", ReturnURL: "https://x.test/", Exp: now + 3600}, "owner")
	if l := s.Grants(); len(l) != 1 || l[0].Rid != "rid-new-000000000000" {
		t.Fatalf("grants %+v", l)
	}
	if fi, err := os.Stat(s.GrantFile); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("grant file: %v", err)
	}
}

func TestValidReturnURL(t *testing.T) {
	for _, ok := range []string{
		"https://app.nasselle.com/dashboard/?planChange=return#/",
		"https://app.yundera.com/dashboard/",
		"https://example.com:8443/a/b?x=1&y=2#frag",
	} {
		if !validReturnURL(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{
		"http://app.nasselle.com/dashboard/",
		"https:///nohost",
		"https://user:pw@app.nasselle.com/",
		"javascript:alert(1)",
		"https://app.nasselle.com/\"><script>",
		"https://app.nasselle.com/ space",
		"https://app.nasselle.com/'quote",
		"//app.nasselle.com/",
		"https://app.nasselle.com/" + strings.Repeat("a", 2048),
	} {
		if validReturnURL(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}
