package server

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/flaps"
)

// DefaultOIDCIssuer is where the tokens' issuer is unless Options.OIDCIssuer
// says otherwise: this server at its default address.
const DefaultOIDCIssuer = "http://localhost:4280" + OIDCPath

// OIDCPath is the path this server answers the issuer's documents under.
const OIDCPath = "/_mudflaps/oidc"

// oidcTokenTTL is how long a token is valid: exp less iat in Fly's example.
const oidcTokenTTL = 10 * time.Minute

// principalTag starts the claims AWS reads as principal tags.
const principalTag = "https://aws.amazon.com/tags/principal_tags/"

// oidcClaims are the claims a token may have, in the order Fly's discovery
// document lists them (which also has image_tag).
var oidcClaims = []string{"sub", "aud", "exp", "iat", "iss", "jti", "nbf", "org_name", "app_name", "machine_name",
	"org_id", "app_id", "machine_id", "machine_version", "region", "image", "image_digest"}

// createOIDCToken handles POST /v1/tokens/oidc: a JWT, in plain text, that names
// the machine that asks. That is the machine whose /.fly/api the request came
// over; one from elsewhere, where Fly would go by its token, is refused.
func (s *Server) createOIDCToken(w http.ResponseWriter, r *http.Request) {
	appName, mID, ok := backend.CallingMachine(r.Context())
	if !ok {
		s.writeError(w, http.StatusForbidden, "unauthorized: a machine asks for its OIDC token over its /.fly/api")
		return
	}
	var req flaps.CreateOIDCTokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	m, err := s.store.GetMachine(appName, mID)
	if s.handleLookupError(w, err) {
		return
	}
	app, err := s.store.GetApp(appName)
	if s.handleLookupError(w, err) {
		return
	}
	token, err := s.oidc.Sign(s.tokenClaims(app, m, req))
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "signing the token: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(token))
}

// tokenClaims are the claims of Fly's documented token.
func (s *Server) tokenClaims(app flaps.App, m flaps.Machine, req flaps.CreateOIDCTokenRequest) map[string]any {
	org, now := app.Organization, s.clk.Now().Unix()
	orgID := strconv.FormatInt(org.InternalNumericID, 10)
	claims := map[string]any{
		"app_id":          strconv.FormatInt(app.InternalNumericID, 10),
		"app_name":        app.Name,
		"aud":             defaultString(req.Audience, "https://fly.io/"+org.Slug),
		"exp":             now + int64(oidcTokenTTL/time.Second),
		"iat":             now,
		"iss":             s.oidc.URL(org.Slug),
		"jti":             newUUID(),
		"machine_id":      m.ID,
		"machine_name":    m.Name,
		"machine_version": m.InstanceID,
		"nbf":             now,
		"org_id":          orgID,
		"org_name":        org.Slug,
		"region":          m.Region,
		"sub":             org.Slug + ":" + app.Name + ":" + m.Name,
	}
	if m.Config != nil {
		claims["image"] = m.Config.Image
		// Only a reference that pins the digest tells it.
		if _, digest, ok := strings.Cut(m.Config.Image, "@"); ok {
			claims["image_digest"] = digest
		}
	}
	if req.AWSPrincipalTags {
		for tag, v := range map[string]string{"FlyAppName": app.Name, "FlyOrgSlug": org.Slug, "FlyOrgId": orgID,
			"FlyMachineName": m.Name, "FlyRegion": m.Region} {
			claims[principalTag+tag] = v
		}
	}
	return claims
}

// oidcDiscovery handles an organization's /.well-known/openid-configuration.
func (s *Server) oidcDiscovery(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.oidc.Discovery(r.PathValue("org"), oidcClaims))
}

// oidcKeys handles an organization's /.well-known/jwks.
func (s *Server) oidcKeys(w http.ResponseWriter, _ *http.Request) {
	keys, err := s.oidc.JWKS()
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "making the signing key: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

// newUUID returns a random UUID (version 4).
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
