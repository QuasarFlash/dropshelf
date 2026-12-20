package auth

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// CookieKind identifies which of the three cookies, or which sealed OAuth value, a value belongs to. It is bound into every sealed
// value as associated data, so a cookie minted for one kind can never open as another.
type CookieKind string

const (
	// CookieSession is the control-plane session cookie, __Host- prefixed so no sibling host can set it.
	CookieSession CookieKind = "session"
	// CookieVisitor is the drop-host cookie, __Secure- prefixed and scoped to the base domain so it
	// reaches every <slug>.<baseDomain>.
	CookieVisitor CookieKind = "visitor"
	// CookieAuthState is the short-lived login state carried between /auth/login and /auth/callback.
	CookieAuthState CookieKind = "auth"
	// CookieLink is a browser link's session on drop hosts (design 2026-11-29): one drop, a fixed life,
	// never renewed. It is a kind and a cookie of its own, so a build that does not know it reads
	// nothing from it, and a real sign-in on the same browser never has to share a name with it.
	CookieLink CookieKind = "link"

	// The OAuth server (design 2026-10-03) seals three values that are never cookies with the same
	// codec, each under a kind of its own so that none of them opens as another or as a cookie: the
	// consent form's validated request, the authorization code, and a grant's current refresh token.
	SealOAuthRequest CookieKind = "oauth-request"
	SealOAuthCode    CookieKind = "oauth-code"
	SealOAuthRefresh CookieKind = "oauth-refresh"

	// SealConnectorSecret is a connector source's credential at rest (connectors design 2026-10-26
	// section 6.3). It is sealed with connectors.secrets, a codec of its own, and the kind keeps it
	// from ever opening as a cookie even if the same secret were configured for both.
	SealConnectorSecret CookieKind = "connector-secret"

	// SealConnectorSignIn is a member's sign-in to a source between its start and their return,
	// sealed with connectors.secrets: a kind of its own, so it never opens as a credential.
	SealConnectorSignIn CookieKind = "connector-signin"
)

// ErrBadCookie is the only error Open and Read report for a value that does not verify. Every failure
// (absent, malformed, truncated, wrong kind, wrong key, tampered) looks identical to the caller.
var ErrBadCookie = errors.New("auth: cookie missing or invalid")

// SessionClaims is the payload of the session and visitor cookies. The admin flag and the disabled
// state are never in the cookie; they are read from the user row so a revocation takes effect.
type SessionClaims struct {
	UserID    string `json:"u"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// LinkClaims is the payload of the link cookie: the member, the one drop the session is good for, and
// when it was issued and ends.
type LinkClaims struct {
	ArchiveGeneration int64  `json:"ag,omitempty"`
	UserID            string `json:"u"`
	DropID            string `json:"d"`
	IssuedAt          int64  `json:"iat"`
	ExpiresAt         int64  `json:"exp"`
}

// NeedsRenewal reports whether the cookie is past half its TTL, the point at which spec 9.3 says a
// fresh one is issued.
func (c SessionClaims) NeedsRenewal(now time.Time, ttl time.Duration) bool {
	return now.After(time.Unix(c.IssuedAt, 0).Add(ttl / 2))
}

// AuthState is the payload of the login-state cookie set by /auth/login and read by /auth/callback.
type AuthState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	ReturnTo string `json:"r"`
	IssuedAt int64  `json:"iat"`
}

// Codec seals and opens the three cookies. One AEAD is derived per secret; the first seals, all open.
// A Codec holds no mutable state once built, so the one the server constructs at startup is safe to
// use from every request goroutine.
type Codec struct {
	aeads  []cipher.AEAD
	secure bool
	domain string
}

const (
	minSecretBytes = 32
	// wireVersion prefixes every sealed value so the format can change without every cookie in the
	// wild becoming ambiguous.
	wireVersion = 0x01
	hkdfInfo    = "dropshelf cookie v1"
	// sealedMinLen is the shortest value the wire format can produce: the version byte, the nonce and
	// the authentication tag, with an empty plaintext.
	sealedMinLen = 1 + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
)

// NewCodec derives one key per secret. The first secret seals, every secret opens, so rotation is
// prepending a secret and, once old cookies have expired, dropping the last one. secure is
// publicBaseURL's scheme being https; baseDomain scopes the visitor cookie.
func NewCodec(secrets []string, secure bool, baseDomain string) (*Codec, error) {
	if len(secrets) == 0 {
		return nil, errors.New("auth: at least one session secret is required")
	}
	c := &Codec{secure: secure, domain: baseDomain}
	for i, s := range secrets {
		if len(s) < minSecretBytes {
			return nil, fmt.Errorf("auth: session secret %d is shorter than %d bytes", i, minSecretBytes)
		}
		key := make([]byte, chacha20poly1305.KeySize)
		if _, err := io.ReadFull(hkdf.New(sha256.New, []byte(s), nil, []byte(hkdfInfo)), key); err != nil {
			return nil, fmt.Errorf("auth: deriving cookie key %d: %w", i, err)
		}
		// Building the AEAD here rather than per request is what lets Seal and Open have no error path
		// but the caller's own: the only failure is a wrong key length, and that is settled now.
		a, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, fmt.Errorf("auth: cookie cipher %d: %w", i, err)
		}
		c.aeads = append(c.aeads, a)
	}
	return c, nil
}

// CookieName is the naming rule for all three cookies, in one place. The __Host- prefix makes browsers
// refuse the cookie unless it is Secure, has Path=/ and no Domain, which is exactly what keeps a drop
// subdomain from planting it. Over plain http (local development) browsers refuse prefixed cookies, so
// the prefixes are dropped. secure is publicBaseURL's scheme being https, the same flag NewCodec takes.
//
// It is exported because anything that tells a client which cookie to send (the OpenAPI document's
// session security scheme) has to name the cookie this server actually sets, on http instances too.
func CookieName(kind CookieKind, secure bool) string {
	base := "dropshelf_" + string(kind)
	if !secure {
		return base
	}
	if kind == CookieVisitor || kind == CookieLink {
		return "__Secure-" + base
	}
	return "__Host-" + base
}

// Name returns the cookie name for kind under this codec's scheme.
func (c *Codec) Name(kind CookieKind) string { return CookieName(kind, c.secure) }

// aad is the associated data every sealed value is bound to. The kind is in it so a cookie minted
// for one kind can never open as another, and the wire version byte is in it so the byte on the
// front of the envelope is authenticated rather than merely inspected. Open passes the byte it read
// off the wire, so once a second format exists the prefix cannot be rewritten to steer Open: a
// value sealed under one version fails the tag check under any other, whatever the guard below does.
func aad(kind CookieKind, version byte) []byte {
	return append([]byte(kind), version)
}

// Seal encrypts v as JSON under the first key, bound to the cookie kind and the wire version.
func (c *Codec) Seal(kind CookieKind, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("auth: sealing %s cookie: %w", kind, err)
	}
	a := c.aeads[0]
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("auth: sealing %s cookie: %w", kind, err)
	}
	out := make([]byte, 0, sealedMinLen+len(plain))
	out = append(out, wireVersion)
	out = append(out, nonce...)
	out = a.Seal(out, nonce, plain, aad(kind, wireVersion))
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// Open tries every key in order. Any failure is ErrBadCookie: the caller learns nothing about which
// check failed, and neither does whoever forged the value. v is only meaningful when Open returns nil.
func (c *Codec) Open(kind CookieKind, value string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < sealedMinLen || raw[0] != wireVersion {
		return ErrBadCookie
	}
	nonce, ct := raw[1:1+chacha20poly1305.NonceSizeX], raw[1+chacha20poly1305.NonceSizeX:]
	ad := aad(kind, raw[0])
	for _, a := range c.aeads {
		plain, err := a.Open(nil, nonce, ct, ad)
		if err != nil {
			continue
		}
		// The tag verified, so this value was sealed by us for this kind. A payload that will not
		// unmarshal is a bad cookie in its own right, not a reason to try the remaining keys.
		if err := json.Unmarshal(plain, v); err != nil {
			return ErrBadCookie
		}
		return nil
	}
	return ErrBadCookie
}

func (c *Codec) cookie(kind CookieKind, value string, maxAge int) *http.Cookie {
	ck := &http.Cookie{
		Name:     c.Name(kind),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
	// Only the visitor and link cookies get a Domain: they have to reach drop hosts. The others are
	// __Host- prefixed, which forbids one.
	if kind == CookieVisitor || kind == CookieLink {
		ck.Domain = c.domain
	}
	return ck
}

// Set writes the cookie for kind. maxAge is the lifetime the browser keeps it for; the payload carries
// its own expiry too, and the server trusts only the payload's.
func (c *Codec) Set(w http.ResponseWriter, kind CookieKind, value string, maxAge time.Duration) {
	http.SetCookie(w, c.cookie(kind, value, int(maxAge/time.Second)))
}

// Clear expires the cookie for kind.
func (c *Codec) Clear(w http.ResponseWriter, kind CookieKind) {
	http.SetCookie(w, c.cookie(kind, "", -1))
}

// Read opens the first cookie of kind's name that verifies. Browsers may send several cookies with one
// name (a drop host can plant one on the shared domain), so every candidate is tried rather than the
// first trusted: a planted duplicate cannot cause a login loop.
func (c *Codec) Read(r *http.Request, kind CookieKind, v any) error {
	for _, ck := range r.CookiesNamed(c.Name(kind)) {
		if err := c.Open(kind, ck.Value, v); err == nil {
			return nil
		}
	}
	return ErrBadCookie
}
