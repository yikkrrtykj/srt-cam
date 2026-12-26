package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/config"
)

func TestLoginSessionAndBruteForceLockout(t *testing.T) {
	hash, err := HashPassword("StrongBroadcast#2026")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(config.AuthConfig{
		Username:      "admin",
		PasswordHash:  hash,
		SessionSecret: "0123456789abcdef0123456789abcdef",
	}, "cluster-secret-token")

	// Valid login
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "198.51.100.5:12345"
	rec := httptest.NewRecorder()
	code, err := mgr.Login(rec, req, "admin", "StrongBroadcast#2026")
	if err != nil || code != http.StatusOK {
		t.Fatalf("valid login failed: code=%d err=%v", code, err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie")
	}

	// Verify session cookie on subsequent request
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	req2.AddCookie(cookies[0])
	user, ok := mgr.AuthenticatedUser(req2)
	if !ok || user != "admin" {
		t.Fatalf("expected authenticated admin, got user=%q ok=%v", user, ok)
	}

	// 5 failed logins from another IP trigger lockout
	for i := 0; i < 5; i++ {
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		badReq.RemoteAddr = "203.0.113.9:5555"
		badRec := httptest.NewRecorder()
		code, _ := mgr.Login(badRec, badReq, "admin", "wrong")
		if code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: code=%d, want 401", i, code)
		}
	}
	lockedReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	lockedReq.RemoteAddr = "203.0.113.9:5556"
	lockedRec := httptest.NewRecorder()
	code, _ = mgr.Login(lockedRec, lockedReq, "admin", "StrongBroadcast#2026")
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 lockout, got %d", code)
	}

	// Cluster Bearer token
	peerReq := httptest.NewRequest(http.MethodGet, "/api/peer/live", nil)
	peerReq.Header.Set("Authorization", "Bearer cluster-secret-token")
	if !mgr.VerifyClusterToken(peerReq) {
		t.Fatalf("expected valid cluster token")
	}
}

func TestHashPasswordMinLength(t *testing.T) {
	if _, err := HashPassword("1234567"); err == nil {
		t.Fatalf("expected 7-character password to be rejected")
	}
	if hash, err := HashPassword("12345678"); err != nil || hash == "" {
		t.Fatalf("expected 8-character password to succeed, got hash=%q err=%v", hash, err)
	}
}

func TestLogoutTrustedProxyAndAttemptCap(t *testing.T) {
	mgr := NewManager(config.AuthConfig{
		Username:       "admin",
		SessionSecret:  "0123456789abcdef0123456789abcdef",
		CookieSecure:   true,
		TrustedProxies: []string{"10.0.0.2"},
	}, "")

	// Plain HTTP Logout must not set Secure cookie
	reqHTTP := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqHTTP.RemoteAddr = "198.51.100.9:1234"
	reqHTTP.Header.Set("X-Forwarded-Proto", "https")
	recHTTP := httptest.NewRecorder()
	mgr.Logout(recHTTP, reqHTTP)
	if cookies := recHTTP.Result().Cookies(); len(cookies) != 1 || cookies[0].Secure {
		t.Fatalf("untrusted proxy X-Forwarded-Proto should not force Secure cookie: %+v", cookies)
	}

	// Trusted proxy Logout over HTTPS must set Secure cookie
	reqTrusted := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqTrusted.RemoteAddr = "10.0.0.2:443"
	reqTrusted.Header.Set("X-Forwarded-Proto", "https")
	reqTrusted.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.2")
	recTrusted := httptest.NewRecorder()
	mgr.Logout(recTrusted, reqTrusted)
	if cookies := recTrusted.Result().Cookies(); len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("trusted proxy HTTPS should set Secure cookie: %+v", cookies)
	}
	if got := mgr.clientIP(reqTrusted); got != "203.0.113.7" {
		t.Fatalf("trusted proxy clientIP = %q, want 203.0.113.7", got)
	}
	if got := mgr.clientIP(reqHTTP); got != "198.51.100.9" {
		t.Fatalf("untrusted proxy clientIP = %q, want remote IP", got)
	}

	// Attempts map stays bounded at maxAttemptEntries
	for i := 0; i < maxAttemptEntries+50; i++ {
		mgr.recordFailure(string(rune('a'+(i%26))) + "-" + httptest.NewRequest(http.MethodGet, "/", nil).RemoteAddr + string(rune(i)))
	}
	mgr.mu.Lock()
	count := len(mgr.attempts)
	mgr.mu.Unlock()
	if count > maxAttemptEntries {
		t.Fatalf("attempts map exceeded cap: got %d > %d", count, maxAttemptEntries)
	}
}
