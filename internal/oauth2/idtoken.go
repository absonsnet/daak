package oauth2

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ID-token validation (upstream Aerion v0.3.7 security item #16, ID-token
// half). Before this, the email and stable-subject (oid+tid) claims were
// read from the token payload with no signature, issuer, audience, expiry,
// nonce or email_verified check at all — decodeIDTokenClaims said so in
// its own comment. The token does arrive from the provider's token
// endpoint over TLS, which limits who could forge one, but the claims
// decide which account the tokens are saved under (reauth and
// incremental-consent identity checks), so they are now only trusted
// after full OIDC validation against the provider's JWKS.
//
// Implemented with the standard library only (RS256/ES256, the algorithms
// Google, Microsoft and typical custom OIDC providers sign with) so no
// new dependency is needed.

// errIDTokenKeysUnavailable marks failures to obtain the provider's
// signing keys (JWKS fetch or, for custom providers, discovery). The
// caller may fall back to the userinfo endpoint in that case — the
// claims are simply not trusted. Every other validation failure is a
// hard rejection: a token that fails signature/issuer/audience/expiry/
// nonce/email_verified checks must never be used, and silently falling
// back would hide a genuinely wrong or forged token.
// errIDTokenRejected marks a token that was present but failed
// validation. WaitForCallback treats it as a hard sign-in failure.
var errIDTokenRejected = errors.New("ID token rejected")

var errIDTokenKeysUnavailable = errors.New("ID token signing keys unavailable")

// idTokenClaims is the subset of ID-token claims Daak acts on.
type idTokenClaims struct {
	Issuer        string          `json:"iss"`
	Subject       string          `json:"sub"`
	Audience      json.RawMessage `json:"aud"` // string or []string
	Expiry        int64           `json:"exp"`
	IssuedAt      int64           `json:"iat"`
	NotBefore     int64           `json:"nbf"`
	Nonce         string          `json:"nonce"`
	Email         string          `json:"email"`
	EmailVerified *bool           `json:"email_verified"` // absent on some providers (Microsoft)
	OID           string          `json:"oid"`            // Microsoft object ID
	TID           string          `json:"tid"`            // Microsoft tenant ID
}

// stableSubject returns the immutable "<tid>:<oid>" identity for
// Microsoft tokens, "" otherwise. Only call on validated claims.
func (c *idTokenClaims) stableSubject() string {
	if c.OID == "" || c.TID == "" {
		return ""
	}
	return c.TID + ":" + c.OID
}

// idTokenClockSkew tolerates small clock differences between this
// machine and the provider when checking exp/iat/nbf.
const idTokenClockSkew = 5 * time.Minute

// validateIDToken verifies an ID token for provider and returns its
// claims. nonce is the value sent in the authorization request (""
// when none was sent, e.g. a flow without the openid scope); when set,
// the token must carry the same nonce. clientID is taken from the
// provider config (the audience the token must be issued for).
func (m *Manager) validateIDToken(ctx context.Context, provider ProviderConfig, idToken, nonce string) (*idTokenClaims, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid ID token format")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeJWTPart(parts[0], &header); err != nil {
		return nil, fmt.Errorf("invalid ID token header: %w", err)
	}
	if header.Alg != "RS256" && header.Alg != "ES256" {
		return nil, fmt.Errorf("ID token uses unsupported signing algorithm %q", header.Alg)
	}
	var claims idTokenClaims
	if err := decodeJWTPart(parts[1], &claims); err != nil {
		return nil, fmt.Errorf("invalid ID token claims: %w", err)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid ID token signature encoding")
	}

	issuers, jwksURL, err := m.idTokenTrustAnchors(ctx, provider)
	if err != nil {
		return nil, err
	}

	keys, err := m.fetchJWKS(ctx, jwksURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errIDTokenKeysUnavailable, err)
	}
	key, err := selectJWKSKey(keys, header.Kid)
	if err != nil {
		return nil, err
	}
	if err := verifyJWTSignature(header.Alg, key, parts[0]+"."+parts[1], signature); err != nil {
		return nil, err
	}

	if err := checkIssuer(issuers, &claims); err != nil {
		return nil, err
	}
	if err := checkAudience(claims.Audience, provider.ClientID); err != nil {
		return nil, err
	}
	now := time.Now()
	if claims.Expiry == 0 {
		return nil, fmt.Errorf("ID token has no expiry")
	}
	if now.After(time.Unix(claims.Expiry, 0).Add(idTokenClockSkew)) {
		return nil, fmt.Errorf("ID token has expired")
	}
	if claims.NotBefore != 0 && now.Add(idTokenClockSkew).Before(time.Unix(claims.NotBefore, 0)) {
		return nil, fmt.Errorf("ID token is not yet valid")
	}
	if claims.IssuedAt != 0 && time.Unix(claims.IssuedAt, 0).After(now.Add(idTokenClockSkew)) {
		return nil, fmt.Errorf("ID token was issued in the future")
	}
	if nonce != "" {
		if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1 {
			return nil, fmt.Errorf("ID token nonce does not match the sign-in request")
		}
	}
	// email_verified is only enforced where the provider supplies it:
	// Google always does; Microsoft Entra ID tokens typically omit it
	// (the email claim there is the account's own address). A present
	// false means the address is not proven to belong to the signer,
	// so it must not decide which account tokens are saved under.
	if claims.Email != "" && claims.EmailVerified != nil && !*claims.EmailVerified {
		return nil, fmt.Errorf("ID token email address is not verified by the provider")
	}
	return &claims, nil
}

// idTokenTrustAnchors resolves the accepted issuers and JWKS URL for a
// provider. Shipped providers carry them in their config. Custom
// providers store only auth/token/userinfo endpoints (the frontend
// auto-fills them from discovery but does not pass issuer/JWKS through),
// so for them the anchors are discovered from the token endpoint's
// origin — the same well-known document the setup flow used. If that
// discovery fails the claims cannot be validated and the caller falls
// back to userinfo without trusting them.
func (m *Manager) idTokenTrustAnchors(ctx context.Context, provider ProviderConfig) (issuers []string, jwksURL string, err error) {
	if provider.JWKSURL != "" && len(provider.Issuers) > 0 {
		return provider.Issuers, provider.JWKSURL, nil
	}
	origin, oerr := endpointOrigin(provider.TokenURL)
	if oerr != nil {
		return nil, "", fmt.Errorf("%w: %v", errIDTokenKeysUnavailable, oerr)
	}
	doc, derr := DiscoverOIDC(ctx, origin)
	if derr != nil {
		return nil, "", fmt.Errorf("%w: discovery from %s failed: %v", errIDTokenKeysUnavailable, origin, derr)
	}
	if doc.Issuer == "" || doc.JWKSURI == "" {
		return nil, "", fmt.Errorf("%w: discovery document from %s has no issuer or jwks_uri", errIDTokenKeysUnavailable, origin)
	}
	return []string{doc.Issuer}, doc.JWKSURI, nil
}

func endpointOrigin(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("cannot derive issuer origin from token endpoint %q", rawURL)
	}
	return u.Scheme + "://" + u.Host, nil
}

// checkIssuer matches the token's iss against the provider's accepted
// issuers. An accepted issuer may contain "{tid}", substituted with the
// token's tid claim — Microsoft's common endpoint issues tokens from
// per-tenant issuers (https://login.microsoftonline.com/<tid>/v2.0),
// so the issuer is only well-formed if it names the token's own tenant.
func checkIssuer(accepted []string, claims *idTokenClaims) error {
	for _, want := range accepted {
		if strings.Contains(want, "{tid}") {
			if claims.TID == "" {
				continue
			}
			want = strings.ReplaceAll(want, "{tid}", claims.TID)
		}
		if claims.Issuer == want {
			return nil
		}
	}
	return fmt.Errorf("ID token issuer %q is not accepted for this provider", claims.Issuer)
}

func checkAudience(raw json.RawMessage, clientID string) error {
	if clientID == "" {
		return fmt.Errorf("no client ID configured to check ID token audience against")
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single == clientID {
			return nil
		}
		return fmt.Errorf("ID token audience %q does not match this app's client ID", single)
	}
	var multi []string
	if err := json.Unmarshal(raw, &multi); err == nil {
		for _, aud := range multi {
			if aud == clientID {
				return nil
			}
		}
		return fmt.Errorf("ID token audience does not include this app's client ID")
	}
	return fmt.Errorf("ID token has no usable audience claim")
}

func decodeJWTPart(part string, out interface{}) error {
	data, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// --- JWKS ---

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"` // RSA modulus
	E   string `json:"e"` // RSA exponent
	Crv string `json:"crv"`
	X   string `json:"x"` // EC x coordinate
	Y   string `json:"y"` // EC y coordinate
}

func (m *Manager) fetchJWKS(ctx context.Context, jwksURL string) ([]jwk, error) {
	if err := ValidateOAuthEndpoint("JWKS endpoint", jwksURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS request to %s returned %d", jwksURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("failed to parse JWKS: %w", err)
	}
	if len(doc.Keys) == 0 {
		return nil, fmt.Errorf("JWKS at %s contains no keys", jwksURL)
	}
	return doc.Keys, nil
}

func selectJWKSKey(keys []jwk, kid string) (crypto.PublicKey, error) {
	for _, k := range keys {
		if kid != "" && k.Kid != kid {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := k.publicKey()
		if err != nil {
			if kid != "" {
				return nil, err
			}
			continue
		}
		return pub, nil
	}
	if kid != "" {
		return nil, fmt.Errorf("ID token signing key %q not found in provider JWKS", kid)
	}
	return nil, fmt.Errorf("no usable signing key in provider JWKS")
}

func (k jwk) publicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, fmt.Errorf("invalid RSA modulus in JWKS")
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
			return nil, fmt.Errorf("invalid RSA exponent in JWKS")
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 | int(b)
		}
		if e < 2 {
			return nil, fmt.Errorf("invalid RSA exponent in JWKS")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported EC curve %q in JWKS", k.Crv)
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, fmt.Errorf("invalid EC x coordinate in JWKS")
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, fmt.Errorf("invalid EC y coordinate in JWKS")
		}
		return &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported key type %q in JWKS", k.Kty)
	}
}

func verifyJWTSignature(alg string, key crypto.PublicKey, signingInput string, signature []byte) error {
	digest := sha256.Sum256([]byte(signingInput))
	switch alg {
	case "RS256":
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("ID token is RS256 but the provider key is not RSA")
		}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature); err != nil {
			return fmt.Errorf("ID token signature verification failed")
		}
		return nil
	case "ES256":
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("ID token is ES256 but the provider key is not EC")
		}
		if len(signature) != 64 {
			return fmt.Errorf("ID token signature verification failed")
		}
		r := new(big.Int).SetBytes(signature[:32])
		s := new(big.Int).SetBytes(signature[32:])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			return fmt.Errorf("ID token signature verification failed")
		}
		return nil
	default:
		return fmt.Errorf("ID token uses unsupported signing algorithm %q", alg)
	}
}
