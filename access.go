package main

// Cloudflare Access: the same login as home-lofi's /hub. Signed in there = signed in here.
// Cloudflare puts the signed-in user's JWT in the Cf-Access-Jwt-Assertion header on the paths the
// Access application covers, and in the CF_Authorization cookie, which the browser also sends on
// /music (same hostname). The token is checked here against the team's keys, the application's AUD
// tag, the issuer and the expiry, plus HUB_EMAILS. Same rules as home-lofi's lib/access.js.

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type Access struct {
	team, aud string
	emails    []string

	mu    sync.Mutex
	keys  map[string]*rsa.PublicKey
	at    time.Time
	tried time.Time
}

func NewAccess(team, aud, emails string) *Access {
	t := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(team), "https://"), "http://"), "/")
	if t != "" && !strings.Contains(t, ".") {
		t += ".cloudflareaccess.com"
	}
	a := &Access{aud: strings.TrimSpace(aud)}
	if t != "" {
		a.team = "https://" + t
	}
	for _, e := range strings.Split(emails, ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			a.emails = append(a.emails, e)
		}
	}
	return a
}

func (a *Access) On() bool { return a.team != "" && a.aud != "" }

// User returns the signed-in email, or "".
func (a *Access) User(r *http.Request) string {
	if !a.On() {
		return ""
	}
	tok := r.Header.Get("Cf-Access-Jwt-Assertion")
	if tok == "" {
		if c, err := r.Cookie("CF_Authorization"); err == nil {
			tok = c.Value
		}
	}
	if tok == "" || len(tok) > 8192 {
		return ""
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	var head struct{ Alg, Kid string }
	var claims struct {
		Aud   any     `json:"aud"`
		Iss   string  `json:"iss"`
		Exp   float64 `json:"exp"`
		Nbf   float64 `json:"nbf"`
		Email string  `json:"email"`
	}
	if b64json(parts[0], &head) != nil || b64json(parts[1], &claims) != nil || head.Alg != "RS256" {
		return ""
	}
	key := a.key(head.Kid)
	if key == nil {
		return ""
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return ""
	}
	var auds []string
	switch v := claims.Aud.(type) {
	case string:
		auds = []string{v}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				auds = append(auds, s)
			}
		}
	}
	now := float64(time.Now().Unix())
	if !slices.Contains(auds, a.aud) || claims.Iss != a.team || claims.Exp+60 < now || (claims.Nbf != 0 && claims.Nbf-60 > now) {
		return ""
	}
	email := strings.ToLower(claims.Email)
	if email == "" || (len(a.emails) > 0 && !slices.Contains(a.emails, email)) {
		return ""
	}
	return email
}

func b64json(s string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// key returns the team's signing key kid: kept an hour, fetched again (at most once a minute) for a new kid.
func (a *Access) key(kid string) *rsa.PublicKey {
	a.mu.Lock()
	defer a.mu.Unlock()
	fresh := time.Since(a.at) < time.Hour
	if k := a.keys[kid]; k != nil && fresh {
		return k
	}
	if time.Since(a.tried) < time.Minute && (fresh || a.keys != nil) {
		return a.keys[kid]
	}
	a.tried = time.Now()
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(a.team + "/cdn-cgi/access/certs")
	if err != nil {
		return a.keys[kid]
	}
	defer resp.Body.Close()
	var body struct {
		Keys []struct{ Kid, Kty, N, E string } `json:"keys"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&body) != nil {
		return a.keys[kid]
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range body.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || err1 != nil || err2 != nil || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	a.keys, a.at = keys, time.Now()
	return keys[kid]
}
