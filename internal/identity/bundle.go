package identity

import (
	"context"
	"crypto/ecdh"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	BundleTyp = "pcs-identity+jwt"
	BundleAud = "pcs-identity"
	maxJWE    = 16384
)

// Rejected is a bundle refused for a reason the operator should record as the
// box's delivery state (400 with the reason).
type Rejected struct{ Reason string }

func (r Rejected) Error() string { return r.Reason }

func reject(format string, a ...any) error { return Rejected{fmt.Sprintf(format, a...)} }

// Keys are the bundle fields, in the order apply-identity.sh is fed them.
var Keys = []string{"UID", "DOMAIN", "EMAIL", "DOMAIN_UID", "USER_JWT", "PROVIDER_STR"}

// OptionalKeys may be absent; when present they are checked like the rest and
// fed to apply-identity.sh after Keys. BACKUP_SPACE_ID is the box's backup-space
// binding (a spaceId, or "none" once the user unbound it); an orchestrator
// older than it does not send it.
var OptionalKeys = []string{"BACKUP_SPACE_ID"}

// Every value ends up in an env file through a shell script, so each one has a
// strict shape: no quotes, whitespace or `$`. EMAIL may legitimately be empty.
var shapes = map[string]*regexp.Regexp{
	"UID":             regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,128}$`),
	"DOMAIN":          regexp.MustCompile(`^[a-z0-9.-]{1,253}$`),
	"EMAIL":           regexp.MustCompile(`^[A-Za-z0-9._%+@-]{0,254}$`),
	"DOMAIN_UID":      regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,200}$`),
	"USER_JWT":        regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`),
	"PROVIDER_STR":    regexp.MustCompile(`^https://[A-Za-z0-9.-]+,[A-Za-z0-9_.@-]+,[A-Za-z0-9]+$`),
	"BACKUP_SPACE_ID": regexp.MustCompile(`^([0-9a-f]{16,64}|none)$`),
}

type Bundle map[string]string

// Lines is the bundle as apply-identity.sh's stdin.
func (b Bundle) Lines() []byte {
	var s strings.Builder
	for _, k := range Keys {
		s.WriteString(k + "=" + b[k] + "\n")
	}
	for _, k := range OptionalKeys {
		if v, ok := b[k]; ok {
			s.WriteString(k + "=" + v + "\n")
		}
	}
	return []byte(s.String())
}

type Verified struct {
	Host   string
	Iat    int64
	Bundle Bundle
}

// KeyLookup finds the issuer key named kid.
type KeyLookup func(ctx context.Context, kid string) (*rsa.PublicKey, error)

// Open decrypts and verifies a pushed bundle. take is the one-time key lookup;
// keys resolves the issuer's signing key.
func Open(ctx context.Context, jwe string, take func(string) *ecdh.PrivateKey, issuer string, keys KeyLookup, now time.Time) (*Verified, error) {
	cl, err := OpenJWS(ctx, jwe, take, issuer, keys, now, BundleTyp, BundleAud)
	if err != nil {
		return nil, err
	}
	var c struct {
		Host   any `json:"host"`
		Bundle any `json:"bundle"`
	}
	if err := json.Unmarshal(cl.Payload, &c); err != nil {
		return nil, reject("signature: JWT payload is not JSON")
	}

	host, ok := c.Host.(string)
	if !ok || len(host) > 64 {
		return nil, reject("bad host")
	}
	raw, ok := c.Bundle.(map[string]any)
	if !ok {
		return nil, reject("bundle missing")
	}
	b := Bundle{}
	for _, k := range Keys {
		v, ok := raw[k].(string)
		if !ok || len(v) > 4096 || !shapes[k].MatchString(v) {
			return nil, reject("bad %s", k)
		}
		b[k] = v
	}
	for _, k := range OptionalKeys {
		rv, present := raw[k]
		if !present {
			continue
		}
		v, ok := rv.(string)
		if !ok || len(v) > 4096 || !shapes[k].MatchString(v) {
			return nil, reject("bad %s", k)
		}
		b[k] = v
	}
	return &Verified{Host: host, Iat: cl.Iat, Bundle: b}, nil
}

func audIncludes(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}
