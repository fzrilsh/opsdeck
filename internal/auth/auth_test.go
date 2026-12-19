package auth

import (
	"errors"
	"testing"
)

func TestSessionTokenAndPin(t *testing.T) {
	mgr := NewManager("123456", "super-secret-key")
	if !mgr.VerifyPin("123456") {
		t.Fatal("expected valid PIN to verify")
	}
	if mgr.VerifyPin("000000") || mgr.VerifyPin("18030") {
		t.Fatal("expected invalid PIN to fail")
	}

	tok, err := mgr.CreateSessionToken()
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if !mgr.VerifySessionToken(tok) {
		t.Fatal("expected freshly minted token to verify")
	}
	if mgr.VerifySessionToken(tok + "tampered") {
		t.Fatal("expected tampered token to fail")
	}
}

func TestRateLimit(t *testing.T) {
	mgr := NewManager("123456", "secret")
	for i := 0; i < MaxAttempts; i++ {
		allowed, _ := mgr.CheckRateLimit("1.2.3.4")
		if !allowed {
			t.Fatalf("attempt %d should still be allowed", i)
		}
		mgr.RecordFailedAttempt("1.2.3.4")
	}
	allowed, retry := mgr.CheckRateLimit("1.2.3.4")
	if allowed || retry <= 0 {
		t.Fatalf("expected rate limit lockout, got allowed=%v retry=%d", allowed, retry)
	}
	mgr.ClearAttempts("1.2.3.4")
	if allowedAfter, _ := mgr.CheckRateLimit("1.2.3.4"); !allowedAfter {
		t.Fatal("expected clear attempts to unlock IP")
	}
}

func TestChangePinPersistenceAndSessionRevocation(t *testing.T) {
	dataDir := t.TempDir()
	mgr := NewManagerWithDataDir("123456", "super-secret", dataDir)

	oldTok, err := mgr.CreateSessionToken()
	if err != nil {
		t.Fatalf("mint old token: %v", err)
	}
	if !mgr.VerifySessionToken(oldTok) {
		t.Fatal("expected old token valid before change")
	}

	if err := mgr.ChangePin("000000", "246810"); !errors.Is(err, ErrInvalidCurrentPin) {
		t.Fatalf("expected ErrInvalidCurrentPin, got %v", err)
	}
	for _, bad := range []string{"12", "abcdef", "1234567890123"} {
		if err := mgr.ChangePin("123456", bad); !errors.Is(err, ErrInvalidNewPin) {
			t.Fatalf("expected ErrInvalidNewPin for %q, got %v", bad, err)
		}
	}
	if err := mgr.ChangePin("123456", "123456"); !errors.Is(err, ErrSamePin) {
		t.Fatalf("expected ErrSamePin, got %v", err)
	}

	if err := mgr.ChangePin("123456", "246810"); err != nil {
		t.Fatalf("ChangePin failed: %v", err)
	}

	if mgr.VerifyPin("123456") {
		t.Fatal("expected old PIN to stop verifying after change")
	}
	if !mgr.VerifyPin("246810") {
		t.Fatal("expected new PIN to verify after change")
	}
	if mgr.VerifySessionToken(oldTok) {
		t.Fatal("expected old session token to be invalidated after PIN change")
	}

	newTok, err := mgr.CreateSessionToken()
	if err != nil {
		t.Fatalf("mint new token: %v", err)
	}
	if !mgr.VerifySessionToken(newTok) {
		t.Fatal("expected new session token to verify")
	}

	// Simulate server restart reading old env PIN alongside persisted auth-state.json.
	restarted := NewManagerWithDataDir("123456", "super-secret", dataDir)
	if restarted.VerifyPin("123456") {
		t.Fatal("restarted manager should not accept overridden env PIN")
	}
	if !restarted.VerifyPin("246810") {
		t.Fatal("restarted manager should verify persisted new PIN")
	}
	if !restarted.VerifySessionToken(newTok) {
		t.Fatal("restarted manager should honor session minted after PIN change")
	}
	if restarted.VerifySessionToken(oldTok) {
		t.Fatal("restarted manager should reject pre-change session")
	}
}
