package server

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/oidc"
)

// verifyToken checks a token as a cloud that trusts issuer does: it reads the
// issuer's discovery document, then the keys that names, and checks the
// signature. It returns the claims.
func verifyToken(t *testing.T, issuer, token string) map[string]any {
	t.Helper()
	get := func(url string, out any) {
		t.Helper()
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %s, %v", url, resp.Status, err)
		}
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q is not a JWT", token)
	}
	var raw [3][]byte
	for i, p := range parts {
		var err error
		if raw[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
			t.Fatal(err)
		}
	}
	var head struct{ Alg, Kid, Typ string }
	claims := map[string]any{}
	if err := json.Unmarshal(raw[0], &head); err != nil || head.Alg != "RS256" || head.Typ != "JWT" {
		t.Fatalf("header %s, %v; want RS256", raw[0], err)
	}
	if err := json.Unmarshal(raw[1], &claims); err != nil {
		t.Fatal(err)
	}

	var doc oidc.Discovery
	get(issuer+"/.well-known/openid-configuration", &doc)
	if doc.Issuer != issuer || claims["iss"] != issuer {
		t.Fatalf("issuer %q, token of %q; want %q", doc.Issuer, claims["iss"], issuer)
	}
	var keys oidc.JWKS
	get(doc.JWKSURI, &keys)
	for _, k := range keys.Keys {
		if k.KeyID != head.Kid {
			continue
		}
		n, _ := base64.RawURLEncoding.DecodeString(k.N)
		e, _ := base64.RawURLEncoding.DecodeString(k.E)
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], raw[2]); err != nil {
			t.Fatalf("signature: %v", err)
		}
		return claims
	}
	t.Fatalf("no key %q at %s", head.Kid, doc.JWKSURI)
	return nil
}

// TestOIDCToken: a token asked for by a machine names it as Fly's does, for the
// audience asked for, and verifies against the issuer's own documents.
func TestOIDCToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(nil)
	base := "http://" + ts.Listener.Addr().String() + OIDCPath
	clk := clock.NewFake(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	s := New(Options{Version: "test", Clock: clk, OIDCIssuer: base, OIDCKey: key})
	ts.Config.Handler = s.Handler()
	ts.Start()
	t.Cleanup(ts.Close)
	h := &harness{t: t, ts: ts, clk: clk}
	m := h.createStartedMachine("demo")

	// ask sends a request the way a machine's /.fly/api hands it over.
	ask := func(machine, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/tokens/oidc", strings.NewReader(body))
		s.Handler().ServeHTTP(w, r.WithContext(backend.WithCallingMachine(r.Context(), "demo", machine)))
		return w
	}
	w := ask(m.ID, `{"aud":"sts.amazonaws.com"}`)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("token = %d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	claims := verifyToken(t, base+"/personal", w.Body.String())
	now := float64(clk.Now().Unix())
	want := map[string]any{
		"aud": "sts.amazonaws.com", "iss": base + "/personal", "sub": "personal:demo:" + m.Name,
		"iat": now, "nbf": now, "exp": now + 600, "jti": claims["jti"],
		"app_id": "1", "app_name": "demo", "org_id": "1", "org_name": "personal",
		"machine_id": m.ID, "machine_name": m.Name, "machine_version": m.InstanceID,
		"region": m.Region, "image": m.Config.Image,
	}
	for k, v := range want {
		if claims[k] != v {
			t.Errorf("claim %s = %v, want %v", k, claims[k], v)
		}
	}
	if len(claims) != len(want) {
		t.Errorf("claims = %v, want only %v", claims, want)
	}

	// The body is optional; the default audience is Fly's.
	again := verifyToken(t, base+"/personal", ask(m.ID, "").Body.String())
	if again["aud"] != "https://fly.io/personal" || again["jti"] == claims["jti"] || len(again["jti"].(string)) != 36 {
		t.Errorf("claims without a body = %v", again)
	}
	tagged := verifyToken(t, base+"/personal", ask(m.ID, `{"aws_principal_tags":true}`).Body.String())
	if tagged[principalTag+"FlyAppName"] != "demo" || tagged[principalTag+"FlyMachineName"] != m.Name ||
		tagged[principalTag+"FlyOrgSlug"] != "personal" || tagged[principalTag+"FlyOrgId"] != "1" || tagged[principalTag+"FlyRegion"] != m.Region {
		t.Errorf("claims with principal tags = %v", tagged)
	}

	for name, c := range map[string]struct {
		got  *httptest.ResponseRecorder
		code int
	}{
		"an audience that is no string": {ask(m.ID, `{"aud":["a"]}`), http.StatusBadRequest},
		"a machine that is gone":        {ask("nope", ""), http.StatusNotFound},
	} {
		if c.got.Code != c.code {
			t.Errorf("%s = %d %s, want %d", name, c.got.Code, c.got.Body, c.code)
		}
	}
	// Over the API's own port the request names no machine.
	if code, body := h.do(http.MethodPost, "/v1/tokens/oidc", nil, nil); code != http.StatusForbidden {
		t.Errorf("token over the API = %d %s, want 403", code, body)
	}
}

func TestOIDCImageDigest(t *testing.T) {
	s := New(Options{})
	claims := s.tokenClaims(flaps.App{}, flaps.Machine{Config: &flaps.MachineConfig{Image: "app:1@sha256:abc"}}, flaps.CreateOIDCTokenRequest{})
	if claims["image_digest"] != "sha256:abc" || claims["image"] != "app:1@sha256:abc" {
		t.Fatalf("claims = %v, want the digest the reference pins", claims)
	}
	if _, err := Open(Options{OIDCIssuer: "nowhere"}); err == nil {
		t.Fatal("Open with an issuer that is no URL succeeded")
	}
}
