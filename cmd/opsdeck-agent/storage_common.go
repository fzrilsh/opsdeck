package main

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"

	"opsdeck/internal/docker"
)

type storageDockerSummary struct {
	Reachable            bool    `json:"reachable"`
	ImagesTotal          int     `json:"imagesTotal,omitempty"`
	ImagesActive         int     `json:"imagesActive,omitempty"`
	ImagesGB             float64 `json:"imagesGB,omitempty"`
	ImagesReclaimableGB  float64 `json:"imagesReclaimableGB,omitempty"`
	ContainersTotal      int     `json:"containersTotal,omitempty"`
	ContainersRunning    int     `json:"containersRunning,omitempty"`
	ContainersReclaimGB  float64 `json:"containersReclaimableGB,omitempty"`
	VolumesTotal         int     `json:"volumesTotal,omitempty"`
	VolumesGB            float64 `json:"volumesGB,omitempty"`
	VolumesReclaimableGB float64 `json:"volumesReclaimableGB,omitempty"`
	BuildCacheGB         float64 `json:"buildCacheGB,omitempty"`
	BuildCacheReclaimGB  float64 `json:"buildCacheReclaimableGB,omitempty"`
	TotalReclaimableGB   float64 `json:"totalReclaimableGB,omitempty"`
}

func bytesToGB(b uint64) float64 {
	const gb = 1024 * 1024 * 1024
	return math.Round((float64(b)/gb)*100) / 100
}

func summarizeDockerDF(df *docker.DockerDiskUsage) *storageDockerSummary {
	if df == nil {
		return &storageDockerSummary{Reachable: false}
	}
	return &storageDockerSummary{
		Reachable:            true,
		ImagesTotal:          df.ImagesTotal,
		ImagesActive:         df.ImagesActive,
		ImagesGB:             bytesToGB(df.ImagesSizeBytes),
		ImagesReclaimableGB:  bytesToGB(df.ImagesReclaimableBytes),
		ContainersTotal:      df.ContainersTotal,
		ContainersRunning:    df.ContainersRunning,
		ContainersReclaimGB:  bytesToGB(df.ContainersReclaimableBytes),
		VolumesTotal:         df.VolumesTotal,
		VolumesGB:            bytesToGB(df.VolumesSizeBytes),
		VolumesReclaimableGB: bytesToGB(df.VolumesReclaimableBytes),
		BuildCacheGB:         bytesToGB(df.BuildCacheSizeBytes),
		BuildCacheReclaimGB:  bytesToGB(df.BuildCacheReclaimableBytes),
		TotalReclaimableGB:   bytesToGB(df.TotalReclaimableBytes),
	}
}

func expandHomePath(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
