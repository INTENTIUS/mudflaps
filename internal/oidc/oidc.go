// Package oidc is the OpenID Connect issuer behind a machine's tokens, as
// oidc.fly.io is Fly's: it signs them, and gives the discovery document and
// the keys a cloud verifies them with. Each organization has an issuer URL of
// its own; they all share one key.
package oidc

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"sync"
)

// minKeyBits is the smallest RSA key RS256 allows (RFC 7518, 3.3).
const minKeyBits = 2048

// Issuer signs tokens for the organizations' issuer URLs, <base>/<org>.
type Issuer struct {
	base string
	key  func() (*rsa.PrivateKey, error)
}

// New returns the issuer at base, an http or https URL, that signs with key or,
// if that is nil, with one it makes when it is first needed and keeps for its
// lifetime.
func New(base string, key *rsa.PrivateKey) (*Issuer, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("OIDC issuer %q: want an http or https URL without a query", base)
	}
	i := &Issuer{base: strings.TrimRight(base, "/")}
	if key != nil {
		i.key = func() (*rsa.PrivateKey, error) { return key, nil }
	} else {
		i.key = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, minKeyBits) })
	}
	return i, nil
}

// ParseKey reads an RSA private key in PEM, PKCS #1 or PKCS #8.
func ParseKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		any, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("not an RSA private key in PKCS #1 or PKCS #8")
		}
		var ok bool
		if key, ok = any.(*rsa.PrivateKey); !ok {
			return nil, fmt.Errorf("a %T, want an RSA private key", any)
		}
	}
	if bits := key.N.BitLen(); bits < minKeyBits {
		return nil, fmt.Errorf("an RSA key of %d bits, want at least %d", bits, minKeyBits)
	}
	return key, nil
}

// URL is an organization's issuer URL, its tokens' iss.
func (i *Issuer) URL(org string) string { return i.base + "/" + url.PathEscape(org) }

// Sign returns claims as a JWT signed with RS256.
func (i *Issuer) Sign(claims any) (string, error) {
	key, err := i.key()
	if err != nil {
		return "", err
	}
	head, err := json.Marshal(map[string]string{"alg": "RS256", "kid": keyID(&key.PublicKey), "typ": "JWT"})
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed := encode(head) + "." + encode(body)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + encode(sig), nil
}

// Discovery is an issuer's /.well-known/openid-configuration.
type Discovery struct {
	Issuer        string   `json:"issuer"`
	JWKSURI       string   `json:"jwks_uri"`
	SubjectTypes  []string `json:"subject_types_supported"`
	ResponseTypes []string `json:"response_types_supported"`
	Claims        []string `json:"claims_supported"`
	Algorithms    []string `json:"id_token_signing_alg_values_supported"`
	Scopes        []string `json:"scopes_supported"`
}

// Discovery is an organization's discovery document, with Fly's members; claims
// are those its tokens may have.
func (i *Issuer) Discovery(org string, claims []string) Discovery {
	iss := i.URL(org)
	return Discovery{
		Issuer:        iss,
		JWKSURI:       iss + "/.well-known/jwks",
		SubjectTypes:  []string{"public"},
		ResponseTypes: []string{"id_token"},
		Claims:        claims,
		Algorithms:    []string{"RS256"},
		Scopes:        []string{"openid"},
	}
}

// JWKS is a set of public keys.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// JWK is an RSA public key.
type JWK struct {
	KeyID     string `json:"kid"`
	Type      string `json:"kty"`
	N         string `json:"n"`
	E         string `json:"e"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
}

// JWKS is the key the tokens are signed with, for whoever verifies them.
func (i *Issuer) JWKS() (JWKS, error) {
	key, err := i.key()
	if err != nil {
		return JWKS{}, err
	}
	n, e := numbers(&key.PublicKey)
	return JWKS{Keys: []JWK{{KeyID: keyID(&key.PublicKey), Type: "RSA", N: n, E: e, Use: "sig", Algorithm: "RS256"}}}, nil
}

// keyID is a key's RFC 7638 thumbprint: the same key always has the same ID.
func keyID(pub *rsa.PublicKey) string {
	n, e := numbers(pub)
	sum := sha256.Sum256([]byte(`{"e":"` + e + `","kty":"RSA","n":"` + n + `"}`))
	return encode(sum[:])
}

func numbers(pub *rsa.PublicKey) (n, e string) {
	return encode(pub.N.Bytes()), encode(big.NewInt(int64(pub.E)).Bytes())
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
