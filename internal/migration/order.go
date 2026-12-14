// Package migration is the box's side of a Yundera migration order
// (pcs-orchestrator doc/provider-migration.md): Yundera asks this box to move
// itself to a machine Yundera allocated and sealed, and the box runs the move
// with its OWN migration key (mesh migrate.sh). Yundera never logs in.
//
// An order arrives like an identity push (internal/identity): a JWS signed by
// the Yundera Login IdP, encrypted to a one-time key of this box, pushed to a
// public route. It is checked with the same trust code, under its own typ and
// aud, then kept on the host by template-root tools/migration-order.sh. Whether
// it runs without the owner is the box's own flag, PROVIDER_MIGRATION (auto,
// the default, or approve), never the orchestrator's.
package migration

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/yundera/settings-center-app/internal/identity"
)

const (
	OrderTyp = "pcs-migration-order+jwt"
	OrderAud = "pcs-migration-order"
)

// Reasons are shown to the owner; owner-request is the only one the owner
// started themselves (from the dashboard).
var Reasons = map[string]bool{"plan-change": true, "host-retirement": true, "os-phase-out": true, "owner-request": true}

var (
	jtiRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	targetRe  = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31})@([0-9A-Fa-f.:]{2,45})$`)
	hostKeyRe = regexp.MustCompile(`^(ssh-ed25519|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|ecdsa-sha2-nistp521|ssh-rsa) [A-Za-z0-9+/]{40,1000}={0,3}$`)
	urlRe     = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?/[A-Za-z0-9/_.~%?&=+-]*$`)
)

// Order is a verified order. NotBefore and Deadline are Unix seconds (0 = none).
type Order struct {
	Host          string `json:"-"`
	Jti           string `json:"jti"`
	Kind          string `json:"kind"`
	Reason        string `json:"reason,omitempty"`
	Target        string `json:"target,omitempty"`
	TargetHostKey string `json:"targetHostKey,omitempty"`
	StatusURL     string `json:"statusUrl,omitempty"`
	NotBefore     int64  `json:"notBefore"`
	Deadline      int64  `json:"deadline"`
	// Cancels is, on a cancel order, the jti of the start order it withdraws.
	Cancels string `json:"cancels,omitempty"`
	Exp     int64  `json:"exp"`
	// GrantRef is the rid of the migration request the owner allowed in the
	// dashboard flow (grant.go), when the order follows one.
	GrantRef string `json:"grantRef,omitempty"`
	// Granted is set by THIS box, never by the order: the rid of the owner's
	// grant that covered the order when it was stored. A granted order runs
	// like one in auto mode (tools/migration-order.sh run-due reads it).
	Granted string `json:"granted,omitempty"`
}

func reject(format string, a ...any) error {
	return identity.Rejected{Reason: fmt.Sprintf(format, a...)}
}

// parseOrder reads and shape-checks the order's own claims. Every value ends
// up in an argv or a JSON file, so each has a strict shape.
func parseOrder(cl *identity.Claims) (*Order, error) {
	var c struct {
		Host          any    `json:"host"`
		Jti           string `json:"jti"`
		Kind          string `json:"kind"`
		Reason        string `json:"reason"`
		Target        string `json:"target"`
		TargetHostKey string `json:"targetHostKey"`
		StatusURL     string `json:"statusUrl"`
		NotBefore     *int64 `json:"notBefore"`
		Deadline      *int64 `json:"deadline"`
		Cancels       string `json:"cancels"`
		GrantRef      string `json:"grantRef"`
	}
	if err := json.Unmarshal(cl.Payload, &c); err != nil {
		return nil, reject("bad claims")
	}
	host, ok := c.Host.(string)
	if !ok || len(host) > 64 || net.ParseIP(host) == nil {
		return nil, reject("bad host")
	}
	if !jtiRe.MatchString(c.Jti) {
		return nil, reject("bad jti")
	}
	o := &Order{Host: host, Jti: c.Jti, Kind: c.Kind, Exp: cl.Exp}
	switch c.Kind {
	case "cancel":
		if !jtiRe.MatchString(c.Cancels) {
			return nil, reject("bad cancels")
		}
		o.Cancels = c.Cancels
		return o, nil
	case "start":
	default:
		return nil, reject("bad kind")
	}
	if !Reasons[c.Reason] {
		return nil, reject("bad reason")
	}
	m := targetRe.FindStringSubmatch(c.Target)
	if m == nil || m[1] == "root" || net.ParseIP(m[2]) == nil {
		return nil, reject("bad target")
	}
	if !hostKeyRe.MatchString(c.TargetHostKey) {
		return nil, reject("bad targetHostKey")
	}
	if len(c.StatusURL) > 2048 || !urlRe.MatchString(c.StatusURL) {
		return nil, reject("bad statusUrl")
	}
	if c.NotBefore == nil || *c.NotBefore < 0 || c.Deadline == nil || *c.Deadline < 0 {
		return nil, reject("bad notBefore or deadline")
	}
	if *c.Deadline != 0 && *c.Deadline < *c.NotBefore {
		return nil, reject("deadline before notBefore")
	}
	if c.GrantRef != "" && !ridRe.MatchString(c.GrantRef) {
		return nil, reject("bad grantRef")
	}
	o.GrantRef = c.GrantRef
	o.Reason, o.Target, o.TargetHostKey, o.StatusURL = c.Reason, c.Target, c.TargetHostKey, c.StatusURL
	o.NotBefore, o.Deadline = *c.NotBefore, *c.Deadline
	return o, nil
}

// Fingerprint is the OpenSSH SHA256 fingerprint of a host key ("SHA256:…"),
// what `ssh-keygen -lf` prints and what the owner can compare.
func Fingerprint(hostKey string) string {
	_, b64, ok := strings.Cut(hostKey, " ")
	if !ok {
		return ""
	}
	if i := strings.IndexByte(b64, ' '); i >= 0 {
		b64 = b64[:i]
	}
	blob, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// Mode reads PROVIDER_MIGRATION with the polarity of template-root
// library/provider-migration.sh: "approve" is the only opt-out, anything else
// (absent included) is "auto".
func Mode(flag string) string {
	if strings.EqualFold(strings.TrimSpace(flag), "approve") {
		return "approve"
	}
	return "auto"
}

// clientKeyRe is this box's migration public key as migrate.sh key prints it
// (a comment is allowed).
var clientKeyRe = regexp.MustCompile(`^(ssh-ed25519|ecdsa-sha2-nistp256|ssh-rsa) [A-Za-z0-9+/]{40,1000}={0,3}( [A-Za-z0-9@._+-]{0,100})?$`)

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
