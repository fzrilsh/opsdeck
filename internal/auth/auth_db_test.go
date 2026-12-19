package auth

import "testing"

func TestSetDBNilSafe(t *testing.T) {
	mgr := NewManager("123456", "secret")
	if err := mgr.SetDB(nil); err != nil {
		t.Fatalf("SetDB(nil) failed: %v", err)
	}
	if !mgr.VerifyPin("123456") {
		t.Fatal("expected VerifyPin to continue working after SetDB(nil)")
	}
}
