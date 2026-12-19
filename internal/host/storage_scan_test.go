package host

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirSizeBytesAndTopDirEntries(t *testing.T) {
	root := t.TempDir()

	bigDir := filepath.Join(root, "bigdir")
	smallDir := filepath.Join(root, "smalldir")
	if err := os.MkdirAll(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(smallDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigDir, "a.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(smallDir, "b.bin"), make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top.dmg"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink should be skipped rather than double-counting.
	if err := os.Symlink(filepath.Join(root, "top.dmg"), filepath.Join(root, "link.dmg")); err != nil {
		t.Fatal(err)
	}

	sz, partial := DirSizeBytes(context.Background(), root, 5*time.Second)
	if partial {
		t.Fatalf("did not expect partial scan for small temp dir")
	}
	if sz != 4096+512+8192 {
		t.Fatalf("expected total 12800 bytes (skipping symlink), got %d", sz)
	}

	entries, topPartial := TopDirEntries(context.Background(), root, "/var/log", 2, 5*time.Second)
	if topPartial {
		t.Fatalf("did not expect partial top scan")
	}
	if len(entries) != 2 {
		t.Fatalf("expected topN=2 entries, got %d (%+v)", len(entries), entries)
	}
	if entries[0].Name != "top.dmg" || entries[0].Path != "/var/log/top.dmg" || entries[0].SizeBytes != 8192 {
		t.Fatalf("unexpected first entry: %+v", entries[0])
	}
	if entries[1].Name != "bigdir" || entries[1].Path != "/var/log/bigdir" || entries[1].SizeBytes != 4096 {
		t.Fatalf("unexpected second entry: %+v", entries[1])
	}
}
