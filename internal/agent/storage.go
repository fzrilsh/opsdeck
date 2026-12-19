package agent

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/docker"
	"opsdeck/internal/host"
)

type neoliteHostMount struct {
	HostPrefix      string
	ContainerPrefix string
	Risk            string
	Note            string
}

var neoliteHostMounts = []neoliteHostMount{
	{
		HostPrefix:      "/var/log",
		ContainerPrefix: "/host-fs/var-log",
		Risk:            "safe_cache",
		Note:            "System and journal logs; vacuum with journalctl --vacuum-size=200M or truncate large logs",
	},
	{
		HostPrefix:      "/tmp",
		ContainerPrefix: "/host-fs/tmp",
		Risk:            "review_first",
		Note:            "Temporary files; inspect before deleting active tmux or socket files",
	},
	{
		HostPrefix:      "/var/cache/apt",
		ContainerPrefix: "/host-fs/var-cache-apt",
		Risk:            "safe_cache",
		Note:            "APT package cache; clear with sudo apt-get clean",
	},
	{
		HostPrefix:      "/home/deploy",
		ContainerPrefix: "/host-fs/home-deploy",
		Risk:            "review_first",
		Note:            "Deployed services, scripts, data, and app logs; drill down before deleting",
	},
}

// mapNeoliteHostPath maps a clean host path (/var/log, /tmp, /var/cache/apt, /home/deploy or subpaths)
// into the read-only container mount path (or falls back to the direct host path if /host-fs is not mounted).
func mapNeoliteHostPath(rawPath string) (cleanHostPath string, containerPath string, err error) {
	cleaned := path.Clean("/" + strings.TrimSpace(rawPath))
	for _, m := range neoliteHostMounts {
		if cleaned == m.HostPrefix || strings.HasPrefix(cleaned, m.HostPrefix+"/") {
			rel := strings.TrimPrefix(cleaned, m.HostPrefix)
			rel = strings.TrimPrefix(rel, "/")
			mapped := m.ContainerPrefix
			if rel != "" {
				mapped = filepath.Join(m.ContainerPrefix, filepath.FromSlash(rel))
			}
			if _, serr := os.Stat(m.ContainerPrefix); serr == nil {
				return cleaned, mapped, nil
			}
			// Fallback when running directly on host/non-container dev without /host-fs mounts.
			return cleaned, cleaned, nil
		}
	}
	return "", "", fmt.Errorf("path %q is outside inspectable neolite roots (/var/log, /tmp, /home/deploy, /var/cache/apt)", rawPath)
}

func resolveNeoliteScanRoot(m neoliteHostMount) (string, bool) {
	if _, err := os.Stat(m.ContainerPrefix); err == nil {
		return m.ContainerPrefix, true
	}
	return m.HostPrefix, false
}

func collectNeoliteStorageBreakdown(ctx context.Context, deps BuiltinDeps, reqPath string, topN int) (string, error) {
	if topN <= 0 {
		topN = 10
	}
	if topN > 20 {
		topN = 20
	}

	if strings.TrimSpace(reqPath) != "" {
		cleanHost, containerPath, err := mapNeoliteHostPath(reqPath)
		if err != nil {
			return "", err
		}
		info, serr := os.Stat(containerPath)
		if serr != nil {
			return "", fmt.Errorf("neolite path %q inaccessible: %w", cleanHost, serr)
		}
		if !info.IsDir() {
			sz := uint64(0)
			if info.Size() > 0 {
				sz = uint64(info.Size())
			}
			return mustCompactJSON(map[string]any{
				"device": "neolite",
				"mode":   "drilldown",
				"path":   cleanHost,
				"entries": []host.StorageEntry{{
					Name:      path.Base(cleanHost),
					Path:      cleanHost,
					Type:      "file",
					SizeBytes: sz,
					SizeGB:    host.BytesToGB(sz),
				}},
			}), nil
		}
		entries, partial := host.TopDirEntries(ctx, containerPath, cleanHost, topN, 10*time.Second)
		return mustCompactJSON(map[string]any{
			"device":  "neolite",
			"mode":    "drilldown",
			"path":    cleanHost,
			"partial": partial,
			"entries": entries,
		}), nil
	}

	const minBucketBytes uint64 = 10 * 1024 * 1024 // 10 MiB

	var (
		diskSummary map[string]any
		dockerDF    *docker.DockerDiskUsage
		topVarLog   []host.StorageEntry
		topTmp      []host.StorageEntry
		wg          sync.WaitGroup
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		remote := host.CollectNeoliteLocal(ctx, deps.RemoteDocker, deps.Config.SSHHost, deps.Config.SSHPort)
		if remote.Disk != nil {
			diskSummary = map[string]any{
				"label":       remote.Disk.Label,
				"mount":       remote.Disk.Mount,
				"usedGB":      host.BytesToGB(remote.Disk.UsedBytes),
				"freeGB":      host.BytesToGB(remote.Disk.AvailableBytes),
				"totalGB":     host.BytesToGB(remote.Disk.TotalBytes),
				"usedPercent": remote.Disk.UsedPercent,
			}
		}
	}()
	go func() {
		defer wg.Done()
		if deps.RemoteDocker != nil {
			if df, derr := deps.RemoteDocker.SystemDF(ctx); derr == nil {
				dockerDF = df
			}
		}
	}()
	go func() {
		defer wg.Done()
		for _, m := range neoliteHostMounts {
			if m.HostPrefix == "/var/log" {
				scanPath, _ := resolveNeoliteScanRoot(m)
				if sz, _ := host.DirSizeBytes(ctx, scanPath, 3*time.Second); sz >= 100*1024*1024 {
					topVarLog, _ = host.TopDirEntries(ctx, scanPath, m.HostPrefix, 5, 4*time.Second)
				}
				break
			}
		}
	}()
	go func() {
		defer wg.Done()
		for _, m := range neoliteHostMounts {
			if m.HostPrefix == "/tmp" {
				scanPath, _ := resolveNeoliteScanRoot(m)
				if sz, _ := host.DirSizeBytes(ctx, scanPath, 3*time.Second); sz >= 100*1024*1024 {
					topTmp, _ = host.TopDirEntries(ctx, scanPath, m.HostPrefix, 5, 4*time.Second)
				}
				break
			}
		}
	}()

	buckets := make([]host.StorageEntry, 0, len(neoliteHostMounts))
	var bMu sync.Mutex
	var bwg sync.WaitGroup
	for _, m := range neoliteHostMounts {
		mount := m
		bwg.Add(1)
		go func() {
			defer bwg.Done()
			scanPath, mounted := resolveNeoliteScanRoot(mount)
			if !mounted {
				return
			}
			sz, partial := host.DirSizeBytes(ctx, scanPath, 4*time.Second)
			if sz < minBucketBytes {
				return
			}
			bMu.Lock()
			buckets = append(buckets, host.StorageEntry{
				Name:      strings.TrimPrefix(mount.HostPrefix, "/"),
				Path:      mount.HostPrefix,
				Type:      "dir",
				SizeBytes: sz,
				SizeGB:    host.BytesToGB(sz),
				Risk:      mount.Risk,
				Note:      mount.Note,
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

	var safeReclaimBytes uint64
	for _, b := range buckets {
		if b.Risk == "safe_cache" {
			safeReclaimBytes += b.SizeBytes
		}
	}

	var dockerOut any = map[string]any{"reachable": false}
	if dockerDF != nil {
		safeReclaimBytes += dockerDF.BuildCacheReclaimableBytes + dockerDF.ContainersReclaimableBytes
		dockerOut = map[string]any{
			"reachable":               true,
			"imagesTotal":             dockerDF.ImagesTotal,
			"imagesActive":            dockerDF.ImagesActive,
			"imagesGB":                host.BytesToGB(dockerDF.ImagesSizeBytes),
			"imagesReclaimableGB":     host.BytesToGB(dockerDF.ImagesReclaimableBytes),
			"containersTotal":         dockerDF.ContainersTotal,
			"containersRunning":       dockerDF.ContainersRunning,
			"containersReclaimableGB": host.BytesToGB(dockerDF.ContainersReclaimableBytes),
			"volumesTotal":            dockerDF.VolumesTotal,
			"volumesGB":               host.BytesToGB(dockerDF.VolumesSizeBytes),
			"volumesReclaimableGB":    host.BytesToGB(dockerDF.VolumesReclaimableBytes),
			"buildCacheGB":            host.BytesToGB(dockerDF.BuildCacheSizeBytes),
			"buildCacheReclaimableGB": host.BytesToGB(dockerDF.BuildCacheReclaimableBytes),
			"totalReclaimableGB":      host.BytesToGB(dockerDF.TotalReclaimableBytes),
		}
	}

	out := map[string]any{
		"device":                     "neolite",
		"mode":                       "overview",
		"disk":                       diskSummary,
		"docker":                     dockerOut,
		"buckets":                    buckets,
		"estimatedSafeReclaimableGB": host.BytesToGB(safeReclaimBytes),
	}
	if len(topVarLog) > 0 {
		out["topVarLog"] = topVarLog
	}
	if len(topTmp) > 0 {
		out["topTmp"] = topTmp
	}
	return mustCompactJSON(out), nil
}
