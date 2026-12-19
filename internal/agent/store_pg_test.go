package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"opsdeck/internal/db"
)

func TestTranslatePlaceholdersAndSanitizePGTSQuery(t *testing.T) {
	q := `UPDATE messages SET tool_calls_json = ?, note = 'is this ok?' WHERE id = ?`
	got := translatePlaceholders(q)
	want := `UPDATE messages SET tool_calls_json = $1, note = 'is this ok?' WHERE id = $2`
	if got != want {
		t.Fatalf("translatePlaceholders:\ngot:  %q\nwant: %q", got, want)
	}

	ts := sanitizePGTSQuery("how to ship? (opsdeck/vps)! a")
	if ts != "how | to | ship | opsdeck | vps" {
		t.Fatalf("unexpected sanitizePGTSQuery: %q", ts)
	}
}

func TestNewStoreWithPostgresNilAndDesktopFlowOSField(t *testing.T) {
	if _, err := NewStoreWithPostgres(nil); err == nil {
		t.Fatal("expected error for nil pgDB")
	}

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Default OS -> darwin
	f1, err := st.UpsertDesktopFlow(DesktopFlow{
		Name:    "Open Notes",
		AppName: "Notes",
		Steps:   []DesktopFlowStep{{Action: "focus_window", App: "Notes"}},
	}, nil)
	if err != nil {
		t.Fatalf("UpsertDesktopFlow f1 failed: %v", err)
	}
	if f1.OS != "darwin" {
		t.Fatalf("expected default OS 'darwin', got %q", f1.OS)
	}

	// Explicit OS -> windows
	f2, err := st.UpsertDesktopFlow(DesktopFlow{
		Name:    "Open Notepad",
		AppName: "Notepad",
		OS:      "Windows",
		Steps:   []DesktopFlowStep{{Action: "focus_window", App: "Notepad"}},
	}, nil)
	if err != nil {
		t.Fatalf("UpsertDesktopFlow f2 failed: %v", err)
	}
	got2, err := st.GetDesktopFlow(f2.ID)
	if err != nil {
		t.Fatalf("GetDesktopFlow failed: %v", err)
	}
	if got2.OS != "windows" {
		t.Fatalf("expected normalized OS 'windows', got %q", got2.OS)
	}
}

func TestOptionalLivePostgresAgentStore(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("OPSDECK_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("OPSDECK_TEST_DATABASE_URL not set; skipping live Postgres agent store test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pg, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	defer func() { _ = pg.Close() }()

	st, err := NewStoreWithPostgres(pg)
	if err != nil {
		t.Fatalf("NewStoreWithPostgres failed: %v", err)
	}

	sess, err := st.CreateSession("PG Test", "chat", "fast")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	defer func() { _ = st.DeleteSession(sess.ID) }()

	msg, err := st.AddMessage(Message{SessionID: sess.ID, Role: "user", Content: "hello pg"})
	if err != nil {
		t.Fatalf("AddMessage failed: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE messages SET tool_calls_json = ? WHERE id = ?`, `[]`, msg.ID); err != nil {
		t.Fatalf("storeDB.Exec failed: %v", err)
	}
}
