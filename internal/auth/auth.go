// Package auth implements the single-admin login and signed browser sessions.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// SessionCookie is the browser session cookie name.
	SessionCookie = "pg_manager_session"
	sessionTTL    = 8 * time.Hour
)

// Session is the authenticated browser state embedded in a signed cookie.
type Session struct {
	Username  string
	CSRFToken string
	ExpiresAt time.Time
}

// Manager authenticates the environment-configured administrator.
type Manager struct {
	username string
	password string
	secret   []byte
	secure   bool
	now      func() time.Time
}

func NewManager(username, password, secret string, secure bool) *Manager {
	return &Manager{username: username, password: password, secret: []byte(secret), secure: secure, now: time.Now}
}

// ValidCredentials compares both credentials in constant time.
func (m *Manager) ValidCredentials(username, password string) bool {
	usernameOK := subtle.ConstantTimeCompare([]byte(username), []byte(m.username)) == 1
	passwordOK := subtle.ConstantTimeCompare([]byte(password), []byte(m.password)) == 1
	return usernameOK && passwordOK
}

// BasicRequest authenticates an API request using HTTP Basic authentication.
func (m *Manager) BasicRequest(r *http.Request) bool {
	username, password, ok := r.BasicAuth()
	return ok && m.ValidCredentials(username, password)
}

// CreateSession creates a signed, expiring session cookie and its CSRF token.
func (m *Manager) CreateSession() (*http.Cookie, Session, error) {
	csrf, err := randomToken(32)
	if err != nil {
		return nil, Session{}, err
	}
	nonce, err := randomToken(16)
	if err != nil {
		return nil, Session{}, err
	}
	expires := m.now().Add(sessionTTL)
	payload := strings.Join([]string{m.username, strconv.FormatInt(expires.Unix(), 10), csrf, nonce}, "\n")
	value := encode(payload) + "." + encodeBytes(m.sign(payload))
	session := Session{Username: m.username, CSRFToken: csrf, ExpiresAt: expires}
	return &http.Cookie{
		Name: SessionCookie, Value: value, Path: "/", HttpOnly: true,
		Secure: m.secure, SameSite: http.SameSiteStrictMode, Expires: expires, MaxAge: int(sessionTTL.Seconds()),
	}, session, nil
}

// RequestSession validates the session cookie on a request.
func (m *Manager) RequestSession(r *http.Request) (Session, bool) {
	cookie, err := r.Cookie(SessionCookie)
	if err != nil {
		return Session{}, false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return Session{}, false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Session{}, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(signature, m.sign(string(payloadBytes))) {
		return Session{}, false
	}
	fields := strings.Split(string(payloadBytes), "\n")
	if len(fields) != 4 || fields[0] != m.username {
		return Session{}, false
	}
	unix, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return Session{}, false
	}
	expires := time.Unix(unix, 0)
	if !m.now().Before(expires) {
		return Session{}, false
	}
	return Session{Username: fields[0], CSRFToken: fields[2], ExpiresAt: expires}, true
}

// ValidCSRF compares a submitted form token with the session token.
func (m *Manager) ValidCSRF(session Session, submitted string) bool {
	return submitted != "" && subtle.ConstantTimeCompare([]byte(submitted), []byte(session.CSRFToken)) == 1
}

// ClearSession expires the browser cookie.
func (m *Manager) ClearSession() *http.Cookie {
	return &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteStrictMode, MaxAge: -1}
}

// SafeNext restricts post-login redirects to local absolute paths.
func SafeNext(raw string) string {
	if raw == "" {
		return "/clusters"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(raw, "//") {
		return "/clusters"
	}
	return raw
}

func (m *Manager) sign(payload string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func encode(value string) string      { return base64.RawURLEncoding.EncodeToString([]byte(value)) }
func encodeBytes(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }

func randomToken(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate secure token: %w", err)
	}
	return encodeBytes(buffer), nil
}
