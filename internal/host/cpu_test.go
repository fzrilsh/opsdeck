package host

import "testing"

func TestParseProcStatCPUAndDelta(t *testing.T) {
	raw1 := "cpu  1000 50 300 8000 100 10 20 0 0 0\ncpu0 500 25 150 4000 50 5 10 0 0 0\n"
	raw2 := "cpu  1100 50 350 8850 100 10 20 0 0 0\n"

	s1, ok1 := parseProcStatCPU(raw1)
	s2, ok2 := parseProcStatCPU(raw2)
	if !ok1 || !ok2 {
		t.Fatalf("expected valid /proc/stat samples")
	}

	usage, user, sys, ok := computeCPUDelta(s1, s2)
	if !ok || usage == nil || user == nil || sys == nil {
		t.Fatalf("expected valid delta calculation")
	}
	// total delta: 1000, busy delta: 150 -> 15.0% (10.0% user, 5.0% sys)
	if *usage != 15.0 || *user != 10.0 || *sys != 5.0 {
		t.Fatalf("got usage=%.1f user=%.1f sys=%.1f, want 15.0 / 10.0 / 5.0", *usage, *user, *sys)
	}
}

func TestParseTopCPUUsage(t *testing.T) {
	sample := `Processes: 512 total, 2 running, 510 sleeping
CPU usage: 10.86% user, 14.34% sys, 74.79% idle
SharedLibs: 400M resident
CPU usage: 19.95% user, 7.95% sys, 72.10% idle
`
	usage, user, sys := parseTopCPUUsage(sample)
	if usage == nil || user == nil || sys == nil {
		t.Fatalf("expected parsed CPU values from top output")
	}
	if *usage != 27.9 || *user != 20.0 || *sys != 8.0 {
		t.Fatalf("got usage=%.1f user=%.1f sys=%.1f, want 27.9 / 20.0 / 8.0", *usage, *user, *sys)
	}
}
