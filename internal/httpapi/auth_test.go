package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/auth"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
)

func TestHandleAuthChangePin(t *testing.T) {
	dataDir := t.TempDir()
	authMgr := auth.NewManagerWithDataDir("123456", "test-session-secret", dataDir)
	srv := NewServer(config.ServerConfig{DataDir: dataDir}, cache.New(), authMgr, agenthub.NewHub("agent-sec"), nil, nil, nil, nil, nil, nil)
	handler := srv.Routes()

	// 1. Unauthenticated request must return 401.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/auth/change-pin", bytes.NewBufferString(`{"currentPin":"123456","newPin":"654321","confirmPin":"654321"}`))
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// Login to obtain initial session cookie.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"pin":"123456"}`))
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected login 200, got %d", loginRec.Code)
	}
	var oldCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			oldCookie = c
		}
	}
	if oldCookie == nil {
		t.Fatal("expected session cookie from login")
	}

	// 2. Mismatched confirmation returns 400.
	mismatchReq := httptest.NewRequest(http.MethodPost, "/api/auth/change-pin", bytes.NewBufferString(`{"currentPin":"123456","newPin":"654321","confirmPin":"654322"}`))
	mismatchReq.AddCookie(oldCookie)
	mismatchRec := httptest.NewRecorder()
	handler.ServeHTTP(mismatchRec, mismatchReq)
	if mismatchRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 mismatch, got %d", mismatchRec.Code)
	}

	// 3. Wrong current PIN returns 401.
	wrongReq := httptest.NewRequest(http.MethodPost, "/api/auth/change-pin", bytes.NewBufferString(`{"currentPin":"000000","newPin":"654321","confirmPin":"654321"}`))
	wrongReq.AddCookie(oldCookie)
	wrongRec := httptest.NewRecorder()
	handler.ServeHTTP(wrongRec, wrongReq)
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 wrong current pin, got %d", wrongRec.Code)
	}

	// 4. Valid change succeeds, rotates cookie, invalidates old cookie, and updates login PIN.
	okReq := httptest.NewRequest(http.MethodPost, "/api/auth/change-pin", bytes.NewBufferString(`{"currentPin":"123456","newPin":"654321","confirmPin":"654321"}`))
	okReq.AddCookie(oldCookie)
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 change-pin, got %d: %s", okRec.Code, okRec.Body.String())
	}
	var okBody struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &okBody); err != nil || !okBody.OK {
		t.Fatalf("unexpected change-pin body: %s", okRec.Body.String())
	}

	var newCookie *http.Cookie
	for _, c := range okRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			newCookie = c
		}
	}
	if newCookie == nil || newCookie.Value == oldCookie.Value {
		t.Fatal("expected rotated session cookie after PIN change")
	}

	// Old cookie should now be rejected by auth status / protected routes.
	oldCheckReq := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	oldCheckReq.AddCookie(oldCookie)
	oldCheckRec := httptest.NewRecorder()
	handler.ServeHTTP(oldCheckRec, oldCheckReq)
	if !bytes.Contains(oldCheckRec.Body.Bytes(), []byte(`"authenticated":false`)) {
		t.Fatalf("expected old cookie invalidated, got %s", oldCheckRec.Body.String())
	}

	// New cookie should remain authenticated.
	newCheckReq := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	newCheckReq.AddCookie(newCookie)
	newCheckRec := httptest.NewRecorder()
	handler.ServeHTTP(newCheckRec, newCheckReq)
	if !bytes.Contains(newCheckRec.Body.Bytes(), []byte(`"authenticated":true`)) {
		t.Fatalf("expected new cookie valid, got %s", newCheckRec.Body.String())
	}

	// Old PIN login rejected, new PIN login accepted.
	oldLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(oldLoginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"pin":"123456"}`)))
	if oldLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old PIN login 401, got %d", oldLoginRec.Code)
	}
	newLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(newLoginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"pin":"654321"}`)))
	if newLoginRec.Code != http.StatusOK {
		t.Fatalf("expected new PIN login 200, got %d", newLoginRec.Code)
	}
}
