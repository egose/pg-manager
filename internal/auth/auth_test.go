package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSessionRoundTripAndCSRF(t *testing.T) {
	manager := NewManager("admin", "correct-password", "a-test-secret-that-is-at-least-32-characters", false)
	cookie, created, err := manager.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/clusters", nil)
	req.AddCookie(cookie)
	session, ok := manager.RequestSession(req)
	if !ok || session.Username != "admin" || session.CSRFToken != created.CSRFToken {
		t.Fatalf("RequestSession() = %+v, %v", session, ok)
	}
	if !manager.ValidCSRF(session, session.CSRFToken) || manager.ValidCSRF(session, "wrong") {
		t.Fatal("CSRF validation failed")
	}
}

func TestSessionRejectsTamperingAndExpiry(t *testing.T) {
	manager := NewManager("admin", "correct-password", "a-test-secret-that-is-at-least-32-characters", false)
	cookie, _, err := manager.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value + "tampered"})
	if _, ok := manager.RequestSession(req); ok {
		t.Fatal("accepted a tampered session")
	}

	manager.now = func() time.Time { return time.Now().Add(9 * time.Hour) }
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	if _, ok := manager.RequestSession(req); ok {
		t.Fatal("accepted an expired session")
	}
}

func TestCredentialsAndSafeNext(t *testing.T) {
	manager := NewManager("admin", "correct-password", "secret", false)
	if !manager.ValidCredentials("admin", "correct-password") || manager.ValidCredentials("admin", "wrong") {
		t.Fatal("credential validation failed")
	}
	for input, expected := range map[string]string{"": "/clusters", "/jobs": "/jobs", "https://example.com": "/clusters", "//example.com": "/clusters"} {
		if got := SafeNext(input); got != expected {
			t.Errorf("SafeNext(%q) = %q, want %q", input, got, expected)
		}
	}
}
