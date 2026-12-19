//go:build darwin

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/docker"
	"opsdeck/internal/host"
)

type macStorageBucketSpec struct {
	Path string
	Risk string
	Note string
}

func (r *localToolRunner) storageBreakdown(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var p struct {
		Path string `json:"path"`
		TopN int    `json:"top_n"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &p)
	}
	topN := p.TopN
	if topN <= 0 {
		topN = 10
	}
	if topN > 20 {
		topN = 20
	}

	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = os.Getenv("HOME")
	}

	if reqPath := strings.TrimSpace(p.Path); reqPath != "" {
		resolved := expandHomePath(reqPath, home)
		info, serr := os.Stat(resolved)
		if serr != nil {
			return "", fmt.Errorf("path %q inaccessible: %w", resolved, serr)
		}
		if !info.IsDir() {
			return mustJSON(map[string]any{
				"device": "macbook",
				"mode":   "drilldown",
				"path":   resolved,
				"entries": []host.StorageEntry{{
					Name:      filepath.Base(resolved),
					Path:      resolved,
					Type:      "file",
					SizeBytes: uint64(info.Size()),
					SizeGB:    host.BytesToGB(uint64(info.Size())),
				}},
			}), nil
		}
		entries, partial := host.TopDirEntries(ctx, resolved, resolved, topN, 12*time.Second)
		return mustJSON(map[string]any{
			"device":  "macbook",
			"mode":    "drilldown",
			"path":    resolved,
			"partial": partial,
			"entries": entries,
		}), nil
	}

	const minBucketBytes uint64 = 10 * 1024 * 1024 // 10 MiB

	type volSummary struct {
		Label       string  `json:"label"`
		Mount       string  `json:"mount"`
		UsedGB      float64 `json:"usedGB"`
		FreeGB      float64 `json:"freeGB"`
		TotalGB     float64 `json:"totalGB"`
		UsedPercent float64 `json:"usedPercent"`
	}

	var (
		vols      []volSummary
		dockerDF  *docker.DockerDiskUsage
		topDL     []host.StorageEntry
		topDLPart bool
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		for _, d := range host.CollectMacDisks(ctx) {
			vols = append(vols, volSummary{
				Label:       d.Label,
				Mount:       d.Mount,
				UsedGB:      host.BytesToGB(d.UsedBytes),
				FreeGB:      host.BytesToGB(d.AvailableBytes),
				TotalGB:     host.BytesToGB(d.TotalBytes),
				UsedPercent: d.UsedPercent,
			})
		}
	}()
	go func() {
		defer wg.Done()
		if r.dockerClient != nil {
			if df, derr := r.dockerClient.SystemDF(ctx); derr == nil {
				dockerDF = df
			}
		}
	}()
	go func() {
		defer wg.Done()
		dlPath := filepath.Join(home, "Downloads")
		if sz, _ := host.DirSizeBytes(ctx, dlPath, 2*time.Second); sz >= 50*1024*1024 {
			topDL, topDLPart = host.TopDirEntries(ctx, dlPath, dlPath, 5, 5*time.Second)
		}
	}()

	specs := []macStorageBucketSpec{
		{Path: filepath.Join(home, "Library/Caches/Homebrew"), Risk: "safe_cache", Note: "Clear with brew cleanup --prune=all"},
		{Path: filepath.Join(home, "Library/Caches"), Risk: "safe_cache", Note: "App caches; drill down with path to inspect largest apps"},
		{Path: filepath.Join(home, ".cache/uv"), Risk: "safe_cache", Note: "Python/uv cache; Pocket-TTS uses offline uv cache so rebuilds if cleared"},
		{Path: filepath.Join(home, ".cache/huggingface"), Risk: "review_first", Note: "Contains Pocket-TTS Indonesian voice model; keep if using Voice Call"},
		{Path: filepath.Join(home, ".npm"), Risk: "safe_cache", Note: "Clear with npm cache clean --force"},
		{Path: filepath.Join(home, ".pnpm-store"), Risk: "safe_cache", Note: "Clear with pnpm store prune"},
		{Path: filepath.Join(home, "go/pkg/mod"), Risk: "safe_cache", Note: "Go module cache; clear with go clean -modcache"},
		{Path: filepath.Join(home, "Library/Caches/go-build"), Risk: "safe_cache", Note: "Go build cache; clear with go clean -cache"},
		{Path: filepath.Join(home, "Library/Developer/Xcode/DerivedData"), Risk: "safe_cache", Note: "Xcode build artifacts; safe to delete"},
		{Path: filepath.Join(home, "Library/Developer/CoreSimulator"), Risk: "review_first", Note: "iOS simulators; prune old runtimes via xcrun simctl"},
		{Path: filepath.Join(home, ".Trash"), Risk: "safe_cache", Note: "Trash items waiting to be emptied"},
		{Path: filepath.Join(home, "Library/Containers/com.docker.docker"), Risk: "review_first", Note: "Docker Desktop VM disk image and data"},
		{Path: filepath.Join(home, ".orbstack"), Risk: "review_first", Note: "OrbStack VM disk image and container data"},
		{Path: filepath.Join(home, ".rd"), Risk: "review_first", Note: "Rancher Desktop VM disk image and data"},
		{Path: filepath.Join(home, ".colima"), Risk: "review_first", Note: "Colima Linux VM disk image for Docker"},
		{Path: filepath.Join(home, ".lima"), Risk: "review_first", Note: "Lima VM storage"},
		{Path: filepath.Join(home, "Downloads"), Risk: "review_first", Note: "User downloads; check large installers/archives"},
		{Path: filepath.Join(home, "Library/Application Support"), Risk: "review_first", Note: "App data & caches; drill down before deleting"},
		{Path: "/Applications", Risk: "review_first", Note: "Installed macOS apps; drill down to see largest apps"},
	}

	buckets := make([]host.StorageEntry, 0, len(specs))
	var bMu sync.Mutex
	sem := make(chan struct{}, 4)
	var bwg sync.WaitGroup
	for _, spec := range specs {
		sp := spec
		bwg.Add(1)
		go func() {
			defer bwg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if _, serr := os.Stat(sp.Path); serr != nil {
				return
			}
			sz, partial := host.DirSizeBytes(ctx, sp.Path, 3500*time.Millisecond)
			if sz < minBucketBytes {
				return
			}
			bMu.Lock()
			buckets = append(buckets, host.StorageEntry{
				Name:      filepath.Base(sp.Path),
				Path:      sp.Path,
				Type:      "dir",
				SizeBytes: sz,
				SizeGB:    host.BytesToGB(sz),
				Risk:      sp.Risk,
				Note:      sp.Note,
				Partial:   partial,
			})
			bMu.Unlock()
		}()
	}

	bwg.Wait()
	wg.Wait()

	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].SizeBytes != buckets[j].SizeBytes {
			return buckets[i].SizeBytes > buckets[j].SizeBytes
		}
		return buckets[i].Path < buckets[j].Path
	})
	if len(buckets) > 12 {
		buckets = buckets[:12]
	}

	// Avoid double-counting nested Homebrew / go-build under ~/Library/Caches in total reclaimable estimate.
	var safeReclaimBytes uint64
	libCachesPrefix := filepath.Join(home, "Library/Caches") + string(filepath.Separator)
	hasLibCaches := false
	for _, b := range buckets {
		if b.Path == filepath.Join(home, "Library/Caches") {
			hasLibCaches = true
			break
		}
	}
	for _, b := range buckets {
		if b.Risk == "safe_cache" {
			if hasLibCaches && strings.HasPrefix(b.Path, libCachesPrefix) {
				continue
			}
			safeReclaimBytes += b.SizeBytes
		}
	}
	if dockerDF != nil {
		safeReclaimBytes += dockerDF.BuildCacheReclaimableBytes + dockerDF.ContainersReclaimableBytes
	}

	out := map[string]any{
		"device":                     "macbook",
		"mode":                       "overview",
		"volumes":                    vols,
		"docker":                     summarizeDockerDF(dockerDF),
		"buckets":                    buckets,
		"estimatedSafeReclaimableGB": host.BytesToGB(safeReclaimBytes),
	}
	if len(topDL) > 0 {
		out["topDownloads"] = topDL
		out["topDownloadsPartial"] = topDLPart
	}
	return mustJSON(out), nil
}
