package docker

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestDemuxLogs(t *testing.T) {
	makeFrame := func(stream byte, msg string) []byte {
		hdr := make([]byte, 8)
		hdr[0] = stream
		binary.BigEndian.PutUint32(hdr[4:8], uint32(len(msg)))
		return append(hdr, []byte(msg)...)
	}

	var payload []byte
	payload = append(payload, makeFrame(1, "hello stdout\n")...)
	payload = append(payload, makeFrame(2, "warn stderr\n")...)

	got := DemuxLogs(payload, false)
	want := "hello stdout\nwarn stderr"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	rawTTY := DemuxLogs([]byte("plain tty line\n"), true)
	if rawTTY != "plain tty line" {
		t.Fatalf("got %q for tty", rawTTY)
	}
}

func TestComputeStatsMetrics(t *testing.T) {
	var st apiStatsResponse
	st.CPUStats.CPUUsage.TotalUsage = 200_000_000
	st.PreCPUStats.CPUUsage.TotalUsage = 100_000_000
	st.CPUStats.SystemCPUUsage = 2_000_000_000
	st.PreCPUStats.SystemCPUUsage = 1_000_000_000
	st.CPUStats.OnlineCPUs = 2
	st.MemoryStats.Usage = 100 * 1024 * 1024
	st.MemoryStats.Limit = 200 * 1024 * 1024
	st.MemoryStats.Stats = map[string]uint64{
		"inactive_file": 20 * 1024 * 1024,
	}

	cpuPct, memUsage, memLimit, memPct := ComputeStatsMetrics(st)
	if cpuPct == nil || *cpuPct != 20.0 {
		t.Fatalf("expected cpuPct 20.0, got %v", cpuPct)
	}
	if memUsage == nil || *memUsage != 80*1024*1024 {
		t.Fatalf("expected memUsage 80MiB, got %v", memUsage)
	}
	if memLimit == nil || *memLimit != 200*1024*1024 {
		t.Fatalf("expected memLimit 200MiB, got %v", memLimit)
	}
	if memPct == nil || *memPct != 40.0 {
		t.Fatalf("expected memPct 40.0, got %v", memPct)
	}
}

func TestParseSystemDFResponse(t *testing.T) {
	raw := []byte(`{
		"LayersSize": 5000000000,
		"Images": [
			{"Size": 3000000000, "SharedSize": 500000000, "Containers": 2},
			{"Size": 2500000000, "SharedSize": 500000000, "Containers": 0}
		],
		"Containers": [
			{"SizeRw": 1000000, "State": "running"},
			{"SizeRw": 4000000, "State": "exited"}
		],
		"Volumes": [
			{"UsageData": {"Size": 100000000, "RefCount": 1}},
			{"UsageData": {"Size": 250000000, "RefCount": 0}}
		],
		"BuildCache": [
			{"Size": 1000000000, "InUse": true, "Shared": false},
			{"Size": 1500000000, "InUse": false, "Shared": false}
		]
	}`)

	df, err := parseSystemDFResponse(raw)
	if err != nil {
		t.Fatalf("parseSystemDFResponse failed: %v", err)
	}
	if df.ImagesTotal != 2 || df.ImagesActive != 1 {
		t.Fatalf("unexpected image counts: %+v", df)
	}
	if df.ImagesSizeBytes != 5000000000 || df.ImagesReclaimableBytes != 2000000000 {
		t.Fatalf("unexpected image bytes: %+v", df)
	}
	if df.ContainersTotal != 2 || df.ContainersRunning != 1 || df.ContainersReclaimableBytes != 4000000 {
		t.Fatalf("unexpected container metrics: %+v", df)
	}
	if df.VolumesSizeBytes != 350000000 || df.VolumesReclaimableBytes != 250000000 {
		t.Fatalf("unexpected volume metrics: %+v", df)
	}
	if df.BuildCacheSizeBytes != 2500000000 || df.BuildCacheReclaimableBytes != 1500000000 {
		t.Fatalf("unexpected build cache metrics: %+v", df)
	}
	wantTotalReclaim := uint64(2000000000 + 4000000 + 250000000 + 1500000000)
	if df.TotalReclaimableBytes != wantTotalReclaim {
		t.Fatalf("expected TotalReclaimableBytes=%d, got %d", wantTotalReclaim, df.TotalReclaimableBytes)
	}
}

func TestDemuxDockerStream(t *testing.T) {
	makeFrame := func(stream byte, payload []byte) []byte {
		hdr := make([]byte, 8)
		hdr[0] = stream
		binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
		return append(hdr, payload...)
	}
	var raw bytes.Buffer
	raw.Write(makeFrame(1, []byte("PGDMP")))
	raw.Write(makeFrame(2, []byte("pg_dump: notice\n")))
	raw.Write(makeFrame(1, []byte("-binary")))

	var out, errBuf bytes.Buffer
	if err := demuxDockerStream(&raw, &out, &errBuf); err != nil {
		t.Fatalf("demuxDockerStream failed: %v", err)
	}
	if out.String() != "PGDMP-binary" {
		t.Fatalf("unexpected stdout: %q", out.String())
	}
	if errBuf.String() != "pg_dump: notice\n" {
		t.Fatalf("unexpected stderr: %q", errBuf.String())
	}
}
