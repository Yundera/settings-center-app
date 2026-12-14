package identity

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"strings"
	"time"

	"github.com/yundera/settings-center-app/internal/hostrun"
	"github.com/yundera/settings-center-app/internal/hostverb"
)

// Claims are the registered claims every pushed JWS carries, already checked by
// OpenJWS. Payload is the whole claim set, for the caller's own claims.
type Claims struct {
	Iat     int64
	Exp     int64
	Payload []byte
}

// OpenJWS decrypts a pushed JWE (one-time box key from take) and verifies the
// RS256 JWS inside it: typ, iss, aud, exp and nbf. The identity bundle and the
// migration order (internal/migration) share it; each passes its own typ and
// aud, so one can never be replayed as the other.
func OpenJWS(ctx context.Context, jwe string, take func(string) *ecdh.PrivateKey, issuer string, keys KeyLookup, now time.Time, typ, aud string) (*Claims, error) {
	if jwe == "" || len(jwe) > maxJWE {
		return nil, reject("bad jwe")
	}
	kid, err := jweKid(jwe)
	if err != nil {
		return nil, reject("bad jwe")
	}
	priv := take(kid)
	if priv == nil {
		return nil, reject("unknown or used key")
	}
	plain, err := decryptJWE(jwe, priv)
	if err != nil {
		return nil, reject("cannot decrypt")
	}
	return VerifyJWS(ctx, string(plain), issuer, keys, now, typ, aud)
}

// VerifyJWS verifies a compact RS256 JWS that was not pushed encrypted: typ,
// signature, iss, aud, exp and nbf. A migration request (internal/migration)
// reaches the box in a URL, through the owner's browser: it is not secret,
// only its signature matters.
func VerifyJWS(ctx context.Context, compact string, issuer string, keys KeyLookup, now time.Time, typ, aud string) (*Claims, error) {
	if compact == "" || len(compact) > maxJWE {
		return nil, reject("signature: malformed JWS")
	}
	h, payload, signed, sig, err := splitJWS(compact)
	if err != nil {
		return nil, reject("signature: malformed JWS")
	}
	if h.Alg != "RS256" {
		return nil, reject("signature: unexpected alg %q", h.Alg)
	}
	if !strings.EqualFold(strings.TrimPrefix(strings.ToLower(h.Typ), "application/"), typ) {
		return nil, reject("signature: unexpected \"typ\" JWT header value")
	}
	pub, err := keys(ctx, h.Kid)
	if err != nil {
		// Discovery/JWKS outages are not the push's fault: surface as 500.
		if strings.HasPrefix(err.Error(), "no matching key") {
			return nil, reject("signature: %s", err.Error())
		}
		return nil, err
	}
	if err := verifyRS256(pub, signed, sig); err != nil {
		return nil, reject("signature: signature verification failed")
	}

	var c struct {
		Iss string          `json:"iss"`
		Aud json.RawMessage `json:"aud"`
		Iat *float64        `json:"iat"`
		Exp *float64        `json:"exp"`
		Nbf *float64        `json:"nbf"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, reject("signature: JWT payload is not JSON")
	}
	if c.Iat == nil {
		return nil, reject("signature: missing required \"iat\" claim")
	}
	if c.Exp == nil {
		return nil, reject("signature: missing required \"exp\" claim")
	}
	if c.Iss != issuer {
		return nil, reject("signature: unexpected \"iss\" claim value")
	}
	if !audIncludes(c.Aud, aud) {
		return nil, reject("signature: unexpected \"aud\" claim value")
	}
	if float64(now.Unix()) >= *c.Exp {
		return nil, reject("signature: \"exp\" claim timestamp check failed")
	}
	if c.Nbf != nil && float64(now.Unix()) < *c.Nbf {
		return nil, reject("signature: \"nbf\" claim timestamp check failed")
	}
	return &Claims{Iat: int64(*c.Iat), Exp: int64(*c.Exp), Payload: payload}, nil
}

// HostAddresses lists the addresses on the host's interfaces, CIDR suffix
// dropped: a push is applied only when its `host` claim is one of them.
func HostAddresses(ctx context.Context, run hostrun.Runner) (map[string]bool, error) {
	res, err := run.Run(ctx, hostverb.HostAddrs())
	if err != nil {
		return nil, err
	}
	if err := res.Err(); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, l := range strings.Split(res.Stdout, "\n") {
		if a, _, _ := strings.Cut(strings.TrimSpace(l), "/"); a != "" {
			out[a] = true
		}
	}
	return out, nil
}
