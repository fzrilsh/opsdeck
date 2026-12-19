package host

import "testing"

func TestParseMacDFOutput(t *testing.T) {
	rootOut := `Filesystem     1024-blocks      Used Available Capacity iused      ifree %iused  Mounted on
/dev/disk3s3s1   239362496  19815148   8838084    70%  425798   88380840    0%   /`
	root := parseMacDFOutput(rootOut, "/", "Macintosh HD")
	if root == nil {
		t.Fatalf("expected non-nil root DiskInfo")
	}
	wantRootUsed := uint64(239362496-8838084) * 1024
	if root.Label != "Macintosh HD" || root.Mount != "/" || root.UsedBytes != wantRootUsed || root.UsedPercent != 96.3 {
		t.Fatalf("unexpected root DiskInfo (expected APFS container used=%d pct=96.3): %+v", wantRootUsed, root)
	}
	if root.TotalBytes != 239362496*1024 || root.AvailableBytes != 8838084*1024 {
		t.Fatalf("unexpected root bytes: %+v", root)
	}

	extOut := `Filesystem     1024-blocks      Used Available Capacity iused      ifree %iused  Mounted on
/dev/disk7s1     999999792 403730640 596064684    41% 1514924 5960646840    0%   /Volumes/ExternalSSD`
	ext := parseMacDFOutput(extOut, "/Volumes/ExternalSSD", "ExternalSSD")
	if ext == nil || ext.Label != "ExternalSSD" || ext.UsedPercent != 41 {
		t.Fatalf("unexpected external DiskInfo: %+v", ext)
	}

	spacedOut := `Filesystem     1024-blocks      Used Available Capacity iused      ifree %iused  Mounted on
/dev/disk8s1     500000000 100000000 400000000    20% 12345 400000000    0%   /Volumes/My External SSD`
	spaced := parseMacDFOutput(spacedOut, "/Volumes/My External SSD", "My External SSD")
	if spaced == nil || spaced.Mount != "/Volumes/My External SSD" || spaced.UsedPercent != 20 {
		t.Fatalf("expected spaced mount path to parse cleanly, got %+v", spaced)
	}

	staleDirOut := `Filesystem     1024-blocks      Used Available Capacity iused      ifree %iused  Mounted on
/dev/disk3s3s1   239362496  19815148   8838084    70%  425798   88380840    0%   /`
	if stale := parseMacDFOutput(staleDirOut, "/Volumes/StaleDir", "StaleDir"); stale != nil {
		t.Fatalf("expected nil for stale /Volumes directory falling back to /, got %+v", stale)
	}
}
