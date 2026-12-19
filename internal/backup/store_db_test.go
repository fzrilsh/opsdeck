package backup

import "testing"

func TestStoreSetDBNilSafe(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	if err := st.SetDB(nil); err != nil {
		t.Fatalf("SetDB(nil) failed: %v", err)
	}
	if _, err := st.BuildRecoveryKit("127.0.0.1"); err != nil {
		t.Fatalf("BuildRecoveryKit failed: %v", err)
	}
	audit, err := st.RecoveryAudit()
	if err != nil || len(audit) != 1 {
		t.Fatalf("unexpected audit: %+v err=%v", audit, err)
	}
}
