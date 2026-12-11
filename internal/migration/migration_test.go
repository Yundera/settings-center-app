package migration

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yundera/settings-center-app/internal/hostrun"
	"github.com/yundera/settings-center-app/internal/hostverb"
	"github.com/yundera/settings-center-app/internal/identity"
)

// fixture is testdata/orchestrator-orders.json, produced by the orchestrator's
// own signMigrationOrder + encryptForBox (see testdata/gen.mjs).
type fixture struct {
	Issuer  string            `json:"issuer"`
	Host    string            `json:"host"`
	Now     int64             `json:"now"`
	HostKey string            `json:"hostKey"`
	BoxKeys map[string]string `json:"boxKeys"`
	JWEs    map[string]string `json:"jwes"`
	JWKS    struct {
		Keys []struct {
			N string `json:"n"`
			E string `json:"e"`
		} `json:"keys"`
	} `json:"jwks"`
}

func load(t *testing.T) fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/orchestrator-orders.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) rsaKey(t *testing.T) *rsa.PublicKey {
	n, err1 := base64.RawURLEncoding.DecodeString(f.JWKS.Keys[0].N)
	e, err2 := base64.RawURLEncoding.DecodeString(f.JWKS.Keys[0].E)
	if err1 != nil || err2 != nil {
		t.Fatal("bad jwks")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
}

// fakeHost plays tools/migration-order.sh with its order file in memory.
type fakeHost struct {
	addrs   string
	mode    string
	order   map[string]any
	running bool
	calls   []string
}

func (h *fakeHost) Run(_ context.Context, s hostrun.Spec) (*hostrun.Result, error) {
	if s.Name == "host-addrs" {
		return &hostrun.Result{Stdout: h.addrs}, nil
	}
	if !strings.HasPrefix(s.Name, "migration-order-") {
		return nil, errors.New("unexpected verb " + s.Name)
	}
	action := s.Argv[2]
	h.calls = append(h.calls, strings.Join(s.Argv[2:], " "))
	switch action {
	case "key":
		return &hostrun.Result{Stdout: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAISourceSourceSourceSourceSourceSourceKey mesh-migrate@box\n"}, nil
	case "store":
		var o map[string]any
		_ = json.Unmarshal(s.Stdin, &o)
		o["state"] = "pending"
		h.order = o
		return &hostrun.Result{Stdout: `{"state":"pending"}`}, nil
	case "status":
		b, _ := json.Marshal(map[string]any{"mode": h.mode, "running": h.running, "order": h.order, "run": nil})
		return &hostrun.Result{Stdout: string(b)}, nil
	case "start":
		if h.running {
			return &hostrun.Result{ExitCode: 75}, nil
		}
		h.order["state"], h.running = "started", true
		return &hostrun.Result{Stdout: `{"state":"started"}`}, nil
	case "cancel":
		h.order["state"], h.running = "cancelled", false
		return &hostrun.Result{Stdout: `{"state":"cancelled"}`}, nil
	case "preflight":
		return &hostrun.Result{ExitCode: 1, Stdout: `{"ok":false,"checks":[{"id":"target_sealed","status":"fail"}]}`}, nil
	}
	return nil, errors.New("unexpected action " + action)
}

func newService(t *testing.T, f fixture, h *fakeHost) *Service {
	s := New(&Service{
		Keys:  identity.NewKeyStore(),
		Trust: identity.NewTrust(),
		Run:   h,
		Paths: func() hostverb.Paths {
			return hostverb.Paths{Scripts: "/DATA/AppData/yundera/template/scripts", Root: "/DATA/AppData/yundera"}
		},
		IssuerSetting: func() string { return f.Issuer },
		ModeSetting:   func() string { return h.mode },
		LogFile:       filepath.Join(t.TempDir(), "migration-orders.json"),
		Now:           func() time.Time { return time.Unix(f.Now+10, 0) },
	})
	for kid, d := range f.BoxKeys {
		raw, _ := base64.RawURLEncoding.DecodeString(d)
		k, err := ecdh.X25519().NewPrivateKey(raw)
		if err != nil {
			t.Fatal(err)
		}
		s.Keys.PutKey(kid, k)
	}
	s.Trust.Pin(f.Issuer, "sig-1", f.rsaKey(t))
	return s
}

func push(s *Service, jwe string) (*httptest.ResponseRecorder, PushAnswer) {
	b, _ := json.Marshal(map[string]string{"jwe": jwe})
	w := httptest.NewRecorder()
	s.HandlePush(w, httptest.NewRequest(http.MethodPost, "/api/migration-order/push", bytes.NewReader(b)))
	var a PushAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return w, a
}

const addrs = "127.0.0.1/8\n203.0.113.7/24\n::1/128\n"

func TestAutoOrderDueStartsAtOnce(t *testing.T) {
	f := load(t)
	h := &fakeHost{addrs: addrs}
	s := newService(t, f, h)
	w, a := push(s, f.JWEs["now"])
	if w.Code != 200 || a.State != "started" || a.Mode != "auto" || a.Jti != "order-now-0001" {
		t.Fatalf("push: %d %s", w.Code, w.Body)
	}
	if h.order["targetHostKey"] != f.HostKey || h.order["target"] != "migration@203.0.113.9" {
		t.Fatalf("stored %v", h.order)
	}
	if !strings.Contains(strings.Join(h.calls, ","), "start --by auto") {
		t.Fatalf("calls %v", h.calls)
	}
	// The same order pushed again (a lost answer): its state, nothing restarted.
	n := len(h.calls)
	if w, a := push(s, f.JWEs["now-again"]); w.Code != 200 || a.State != "started" {
		t.Fatalf("re-push: %d %s", w.Code, w.Body)
	}
	for _, c := range h.calls[n:] {
		if c != "status" {
			t.Fatalf("re-push ran %q", c)
		}
	}
	if l := s.Log(); len(l) != 1 || len(l[0].Events) != 1 || !strings.HasSuffix(l[0].Events[0], "started-by-auto") {
		t.Fatalf("log %+v", l)
	}
	// The one-time key is spent: the very same JWE is refused.
	if w, _ := push(s, f.JWEs["now"]); w.Code != 400 || !strings.Contains(w.Body.String(), "unknown or used key") {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
}

func TestNoticeWaitsThenCancel(t *testing.T) {
	f := load(t)
	h := &fakeHost{addrs: addrs}
	s := newService(t, f, h)
	if w, a := push(s, f.JWEs["notice"]); w.Code != 200 || a.State != "scheduled" {
		t.Fatalf("notice: %d %s", w.Code, w.Body)
	}
	if h.running {
		t.Fatal("an order with a notice started at once")
	}
	if w, a := push(s, f.JWEs["cancel"]); w.Code != 200 || a.State != "cancelled" || h.order["state"] != "cancelled" {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
}

func TestApproveModeWaitsForOwner(t *testing.T) {
	f := load(t)
	h := &fakeHost{addrs: addrs, mode: "approve"}
	s := newService(t, f, h)
	if w, a := push(s, f.JWEs["now"]); w.Code != 200 || a.State != "awaiting-approval" || a.Mode != "approve" || h.running {
		t.Fatalf("approve: %d %s running=%v", w.Code, w.Body, h.running)
	}
	if err := s.Start(context.Background(), "owner"); err != nil || !h.running {
		t.Fatalf("owner start: %v", err)
	}
	if err := s.Start(context.Background(), "owner"); !errors.Is(err, ErrRunning) {
		t.Fatalf("second start: %v", err)
	}
	pf, err := s.Preflight(context.Background())
	if err != nil || !strings.Contains(string(pf), "target_sealed") {
		t.Fatalf("preflight: %s %v", pf, err)
	}
}

func TestPushRefusals(t *testing.T) {
	f := load(t)
	cases := []struct {
		name, jwe string
		addrs     string
		code      int
		msg       string
	}{
		{"identity bundle", f.JWEs["identity"], addrs, 400, `unexpected \"typ\"`},
		{"other host", f.JWEs["other-host"], addrs, 403, "host mismatch"},
		{"root target", f.JWEs["root-target"], addrs, 400, "bad target"},
		{"not this box", f.JWEs["now"], "10.0.0.2/24\n", 403, "host mismatch"},
		{"garbage", "x.y.z.w.v", addrs, 400, "bad jwe"},
	}
	for _, c := range cases {
		h := &fakeHost{addrs: c.addrs}
		s := newService(t, f, h)
		w, _ := push(s, c.jwe)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.msg) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
		if h.order != nil {
			t.Errorf("%s: an order was stored", c.name)
		}
	}

	// Expired: a week and a bit later.
	h := &fakeHost{addrs: addrs}
	s := newService(t, f, h)
	s.Now = func() time.Time { return time.Unix(f.Now+8*24*3600, 0) }
	if w, _ := push(s, f.JWEs["now"]); w.Code != 400 || !strings.Contains(w.Body.String(), "exp") {
		t.Fatalf("expired: %d %s", w.Code, w.Body)
	}

	w := httptest.NewRecorder()
	s.HandlePush(w, httptest.NewRequest(http.MethodGet, "/api/migration-order/push", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET push: %d", w.Code)
	}
}

func TestKeyRoute(t *testing.T) {
	f := load(t)
	h := &fakeHost{addrs: addrs}
	s := newService(t, f, h)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		s.HandleKey(w, httptest.NewRequest(http.MethodGet, "/api/migration-order/key", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"publicKey":"ssh-ed25519 AAAA`) {
			t.Fatalf("key: %d %s", w.Code, w.Body)
		}
	}
	if len(h.calls) != 1 {
		t.Fatalf("key not cached: %v", h.calls)
	}
}

func TestModeAndFingerprint(t *testing.T) {
	for in, want := range map[string]string{"": "auto", "auto": "auto", " APPROVE ": "approve", "no": "auto"} {
		if Mode(in) != want {
			t.Errorf("Mode(%q) = %s", in, Mode(in))
		}
	}
	// ssh-keygen -lf of this key prints this fingerprint.
	k := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	if fp := Fingerprint(k); !strings.HasPrefix(fp, "SHA256:") || len(fp) != 50 {
		t.Fatalf("fingerprint %q", fp)
	}
	if Fingerprint("nonsense") != "" {
		t.Fatal("fingerprint of nonsense")
	}
}
