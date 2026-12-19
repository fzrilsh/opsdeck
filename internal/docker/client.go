package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/domain"
)

var ContainerNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type Client struct {
	httpClient *http.Client
	socketPath string
}

func ParseSocketPath(dockerHost string) string {
	trimmed := strings.TrimSpace(dockerHost)
	if trimmed == "" {
		return "/var/run/docker.sock"
	}
	if strings.HasPrefix(trimmed, "unix://") {
		return strings.TrimPrefix(trimmed, "unix://")
	}
	return trimmed
}

func NewClient(dockerHost string) *Client {
	sock := ParseSocketPath(dockerHost)
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sock)
		},
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  false,
	}
	return &Client{
		socketPath: sock,
		httpClient: &http.Client{
			Transport: transport,
		},
	}
}

func (c *Client) doRequest(ctx context.Context, method, path string, timeout time.Duration) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, "http://docker"+path, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

type apiPSContainer struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type apiPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type apiInspectResponse struct {
	Name  string `json:"Name"`
	State struct {
		Status string `json:"Status"`
		Health *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Tty bool `json:"Tty"`
	} `json:"Config"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
		PortBindings map[string][]apiPortBinding `json:"PortBindings"`
	} `json:"HostConfig"`
}

type apiStatsResponse struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func ParsePortBindings(bindings map[string][]apiPortBinding) []domain.PortBindingInfo {
	results := make([]domain.PortBindingInfo, 0)
	for key, list := range bindings {
		if len(list) == 0 {
			continue
		}
		parts := strings.SplitN(key, "/", 2)
		cPort, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		proto := "tcp"
		if len(parts) == 2 && parts[1] != "" {
			proto = parts[1]
		}
		for _, item := range list {
			hPort, err := strconv.Atoi(item.HostPort)
			if err != nil {
				continue
			}
			hostIP := item.HostIP
			if hostIP == "" {
				hostIP = "0.0.0.0"
			}
			results = append(results, domain.PortBindingInfo{
				HostIP:        hostIP,
				HostPort:      hPort,
				ContainerPort: cPort,
				Protocol:      proto,
			})
		}
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].HostPort < results[j].HostPort
	})
	return results
}

func ComputeStatsMetrics(st apiStatsResponse) (cpuPct *float64, memUsage *uint64, memLimit *uint64, memPct *float64) {
	cpuDelta := float64(0)
	if st.CPUStats.CPUUsage.TotalUsage > st.PreCPUStats.CPUUsage.TotalUsage {
		cpuDelta = float64(st.CPUStats.CPUUsage.TotalUsage - st.PreCPUStats.CPUUsage.TotalUsage)
	}
	sysDelta := float64(0)
	if st.CPUStats.SystemCPUUsage > st.PreCPUStats.SystemCPUUsage {
		sysDelta = float64(st.CPUStats.SystemCPUUsage - st.PreCPUStats.SystemCPUUsage)
	}
	online := float64(st.CPUStats.OnlineCPUs)
	if online == 0 {
		online = float64(len(st.CPUStats.CPUUsage.PercpuUsage))
	}
	if online == 0 {
		online = 1
	}
	cpuVal := 0.0
	if sysDelta > 0 && cpuDelta > 0 {
		cpuVal = math.Round((cpuDelta/sysDelta)*online*1000) / 10
	}
	cpuPct = &cpuVal

	if st.MemoryStats.Limit > 0 || st.MemoryStats.Usage > 0 {
		usage := st.MemoryStats.Usage
		var inactive uint64
		if v, ok := st.MemoryStats.Stats["inactive_file"]; ok {
			inactive = v
		} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok {
			inactive = v
		} else if v, ok := st.MemoryStats.Stats["cache"]; ok {
			inactive = v
		}
		if usage > inactive {
			usage -= inactive
		}
		limit := st.MemoryStats.Limit
		memUsage = &usage
		memLimit = &limit
		if limit > 0 {
			pct := math.Round((float64(usage)/float64(limit))*1000) / 10
			memPct = &pct
		}
	}
	return
}

func DemuxLogs(raw []byte, tty bool) string {
	if len(raw) == 0 {
		return ""
	}
	if tty {
		return strings.TrimSpace(string(raw))
	}

	var out strings.Builder
	i := 0
	for i < len(raw) {
		if i+8 > len(raw) {
			out.Write(raw[i:])
			break
		}
		hdr := raw[i : i+8]
		validStream := hdr[0] <= 2 && hdr[1] == 0 && hdr[2] == 0 && hdr[3] == 0
		if !validStream {
			out.Write(raw[i:])
			break
		}
		frameLen := int(binary.BigEndian.Uint32(hdr[4:8]))
		if frameLen < 0 || i+8+frameLen > len(raw) {
			out.Write(raw[i:])
			break
		}
		out.Write(raw[i+8 : i+8+frameLen])
		i += 8 + frameLen
	}
	return strings.TrimSpace(out.String())
}

func (c *Client) Collect(ctx context.Context, target string) domain.DockerInventory {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	status, body, err := c.doRequest(ctx, http.MethodGet, "/containers/json?all=1", 6*time.Second)
	if err != nil {
		errMsg := err.Error()
		return domain.DockerInventory{
			Target:      target,
			Reachable:   false,
			Error:       &errMsg,
			Containers:  make([]domain.DockerContainerInfo, 0),
			CollectedAt: now,
		}
	}
	if status >= 400 {
		errMsg := fmt.Sprintf("Docker Engine HTTP %d: %s", status, strings.TrimSpace(string(body)))
		return domain.DockerInventory{
			Target:      target,
			Reachable:   false,
			Error:       &errMsg,
			Containers:  make([]domain.DockerContainerInfo, 0),
			CollectedAt: now,
		}
	}

	var psRows []apiPSContainer
	if err := json.Unmarshal(body, &psRows); err != nil {
		errMsg := err.Error()
		return domain.DockerInventory{
			Target:      target,
			Reachable:   false,
			Error:       &errMsg,
			Containers:  make([]domain.DockerContainerInfo, 0),
			CollectedAt: now,
		}
	}

	containers := make([]domain.DockerContainerInfo, len(psRows))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup

	for idx, row := range psRows {
		wg.Add(1)
		go func(i int, ps apiPSContainer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			name := ps.ID
			if len(ps.Names) > 0 && ps.Names[0] != "" {
				name = strings.TrimPrefix(ps.Names[0], "/")
			}
			project := ps.Labels["com.docker.compose.project"]
			if project == "" {
				project = "standalone"
			}
			service := ps.Labels["com.docker.compose.service"]
			if service == "" {
				service = name
			}

			state := ps.State
			restartPolicy := "no"
			ports := make([]domain.PortBindingInfo, 0)
			var health *string

			var inspect apiInspectResponse
			if code, ibody, ierr := c.doRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(ps.ID)+"/json", 5*time.Second); ierr == nil && code == http.StatusOK {
				if json.Unmarshal(ibody, &inspect) == nil {
					if state == "" && inspect.State.Status != "" {
						state = inspect.State.Status
					}
					if inspect.HostConfig.RestartPolicy.Name != "" {
						restartPolicy = inspect.HostConfig.RestartPolicy.Name
					}
					ports = ParsePortBindings(inspect.HostConfig.PortBindings)
					if state == "running" && inspect.State.Health != nil && inspect.State.Health.Status != "" {
						h := inspect.State.Health.Status
						health = &h
					}
				}
			}
			if state == "" {
				state = "unknown"
			}

			var cpuPct, memPct *float64
			var memUsage, memLimit *uint64
			if state == "running" {
				if code, sbody, serr := c.doRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(ps.ID)+"/stats?stream=false", 6*time.Second); serr == nil && code == http.StatusOK {
					var st apiStatsResponse
					if json.Unmarshal(sbody, &st) == nil {
						cpuPct, memUsage, memLimit, memPct = ComputeStatsMetrics(st)
					}
				}
			}

			containers[i] = domain.DockerContainerInfo{
				ID:            ps.ID,
				Name:          name,
				Project:       project,
				Service:       service,
				Image:         ps.Image,
				State:         state,
				Status:        ps.Status,
				Health:        health,
				RestartPolicy: restartPolicy,
				Ports:         ports,
				CPUPercent:    cpuPct,
				MemUsageBytes: memUsage,
				MemLimitBytes: memLimit,
				MemPercent:    memPct,
			}
		}(idx, row)
	}
	wg.Wait()

	sort.Slice(containers, func(i, j int) bool {
		ai := 1
		if containers[i].State == "running" {
			ai = 0
		}
		aj := 1
		if containers[j].State == "running" {
			aj = 0
		}
		if ai != aj {
			return ai < aj
		}
		if containers[i].Project != containers[j].Project {
			return containers[i].Project < containers[j].Project
		}
		return containers[i].Name < containers[j].Name
	})

	runningCount := 0
	for _, item := range containers {
		if item.State == "running" {
			runningCount++
		}
	}

	return domain.DockerInventory{
		Target:       target,
		Reachable:    true,
		Error:        nil,
		Containers:   containers,
		RunningCount: runningCount,
		TotalCount:   len(containers),
		CollectedAt:  now,
	}
}

func (c *Client) Control(ctx context.Context, name string, action domain.ContainerAction) error {
	if !ContainerNameRe.MatchString(name) {
		return fmt.Errorf("invalid container name")
	}
	switch action {
	case domain.ActionStart, domain.ActionStop, domain.ActionRestart:
	default:
		return fmt.Errorf("invalid action")
	}

	path := fmt.Sprintf("/containers/%s/%s", url.PathEscape(name), string(action))
	status, body, err := c.doRequest(ctx, http.MethodPost, path, 30*time.Second)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusNotModified || status == http.StatusOK {
		return nil
	}
	return fmt.Errorf("docker %s failed (HTTP %d): %s", action, status, strings.TrimSpace(string(body)))
}

func (c *Client) Logs(ctx context.Context, name string, tail int) (string, error) {
	if !ContainerNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid container name")
	}
	if tail <= 0 {
		tail = 100
	}
	if tail < 10 {
		tail = 10
	}
	if tail > 300 {
		tail = 300
	}

	tty := false
	if code, ibody, ierr := c.doRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", 4*time.Second); ierr == nil && code == http.StatusOK {
		var inspect apiInspectResponse
		if json.Unmarshal(ibody, &inspect) == nil {
			tty = inspect.Config.Tty
		}
	}

	path := fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=1&timestamps=1&tail=%d", url.PathEscape(name), tail)
	status, body, err := c.doRequest(ctx, http.MethodGet, path, 10*time.Second)
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", fmt.Errorf("docker logs failed (HTTP %d): %s", status, strings.TrimSpace(string(body)))
	}
	return DemuxLogs(body, tty), nil
}

type DockerDiskUsage struct {
	ImagesTotal                int    `json:"imagesTotal"`
	ImagesActive               int    `json:"imagesActive"`
	ImagesSizeBytes            uint64 `json:"imagesSizeBytes"`
	ImagesReclaimableBytes     uint64 `json:"imagesReclaimableBytes"`
	ContainersTotal            int    `json:"containersTotal"`
	ContainersRunning          int    `json:"containersRunning"`
	ContainersSizeBytes        uint64 `json:"containersSizeBytes"`
	ContainersReclaimableBytes uint64 `json:"containersReclaimableBytes"`
	VolumesTotal               int    `json:"volumesTotal"`
	VolumesSizeBytes           uint64 `json:"volumesSizeBytes"`
	VolumesReclaimableBytes    uint64 `json:"volumesReclaimableBytes"`
	BuildCacheCount            int    `json:"buildCacheCount"`
	BuildCacheSizeBytes        uint64 `json:"buildCacheSizeBytes"`
	BuildCacheReclaimableBytes uint64 `json:"buildCacheReclaimableBytes"`
	TotalSizeBytes             uint64 `json:"totalSizeBytes"`
	TotalReclaimableBytes      uint64 `json:"totalReclaimableBytes"`
}

type apiSystemDFResponse struct {
	LayersSize int64 `json:"LayersSize"`
	Images     []struct {
		Size       int64 `json:"Size"`
		SharedSize int64 `json:"SharedSize"`
		Containers int64 `json:"Containers"`
	} `json:"Images"`
	Containers []struct {
		SizeRw int64  `json:"SizeRw"`
		State  string `json:"State"`
	} `json:"Containers"`
	Volumes []struct {
		UsageData *struct {
			Size     int64 `json:"Size"`
			RefCount int64 `json:"RefCount"`
		} `json:"UsageData"`
	} `json:"Volumes"`
	BuildCache []struct {
		Size   int64 `json:"Size"`
		InUse  bool  `json:"InUse"`
		Shared bool  `json:"Shared"`
	} `json:"BuildCache"`
}

func (c *Client) SystemDF(ctx context.Context) (*DockerDiskUsage, error) {
	status, body, err := c.doRequest(ctx, http.MethodGet, "/system/df", 15*time.Second)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker /system/df failed (HTTP %d): %s", status, strings.TrimSpace(string(body)))
	}
	return parseSystemDFResponse(body)
}

func parseSystemDFResponse(body []byte) (*DockerDiskUsage, error) {
	var parsed apiSystemDFResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}

	out := &DockerDiskUsage{
		ImagesTotal:     len(parsed.Images),
		ContainersTotal: len(parsed.Containers),
		VolumesTotal:    len(parsed.Volumes),
		BuildCacheCount: len(parsed.BuildCache),
	}

	var imgSum, imgReclaim uint64
	for _, img := range parsed.Images {
		if img.Size > 0 {
			imgSum += uint64(img.Size)
		}
		if img.Containers > 0 {
			out.ImagesActive++
			continue
		}
		if img.Size > 0 {
			shared := int64(0)
			if img.SharedSize > 0 {
				shared = img.SharedSize
			}
			unique := img.Size - shared
			if unique > 0 {
				imgReclaim += uint64(unique)
			}
		}
	}
	if parsed.LayersSize > 0 {
		out.ImagesSizeBytes = uint64(parsed.LayersSize)
		if imgReclaim > out.ImagesSizeBytes {
			imgReclaim = out.ImagesSizeBytes
		}
	} else {
		out.ImagesSizeBytes = imgSum
	}
	out.ImagesReclaimableBytes = imgReclaim

	for _, ctr := range parsed.Containers {
		if ctr.SizeRw > 0 {
			out.ContainersSizeBytes += uint64(ctr.SizeRw)
			if strings.ToLower(strings.TrimSpace(ctr.State)) != "running" {
				out.ContainersReclaimableBytes += uint64(ctr.SizeRw)
			}
		}
		if strings.ToLower(strings.TrimSpace(ctr.State)) == "running" {
			out.ContainersRunning++
		}
	}

	for _, vol := range parsed.Volumes {
		if vol.UsageData == nil || vol.UsageData.Size <= 0 {
			continue
		}
		sz := uint64(vol.UsageData.Size)
		out.VolumesSizeBytes += sz
		if vol.UsageData.RefCount == 0 {
			out.VolumesReclaimableBytes += sz
		}
	}

	for _, bc := range parsed.BuildCache {
		if bc.Size <= 0 {
			continue
		}
		sz := uint64(bc.Size)
		out.BuildCacheSizeBytes += sz
		if !bc.InUse && !bc.Shared {
			out.BuildCacheReclaimableBytes += sz
		}
	}

	out.TotalSizeBytes = out.ImagesSizeBytes + out.ContainersSizeBytes + out.VolumesSizeBytes + out.BuildCacheSizeBytes
	out.TotalReclaimableBytes = out.ImagesReclaimableBytes + out.ContainersReclaimableBytes + out.VolumesReclaimableBytes + out.BuildCacheReclaimableBytes
	return out, nil
}

// RunningContainer describes a currently running Docker container.
type RunningContainer struct {
	Name  string
	Image string
}

// ListRunningContainers returns all currently running containers (name and image)
// without fetching per-container resource stats.
func (c *Client) ListRunningContainers(ctx context.Context) ([]RunningContainer, error) {
	status, body, err := c.doRequest(ctx, http.MethodGet, "/containers/json", 8*time.Second)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker list containers failed (HTTP %d): %s", status, strings.TrimSpace(string(body)))
	}
	var parsed []apiPSContainer
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make([]RunningContainer, 0, len(parsed))
	for _, ctr := range parsed {
		if strings.ToLower(strings.TrimSpace(ctr.State)) != "running" {
			continue
		}
		name := ""
		if len(ctr.Names) > 0 {
			name = strings.TrimPrefix(ctr.Names[0], "/")
		}
		if name == "" {
			continue
		}
		out = append(out, RunningContainer{
			Name:  name,
			Image: ctr.Image,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ContainerMounts returns Destination -> Source bind mount mappings for a container.
func (c *Client) ContainerMounts(ctx context.Context, nameOrID string) (map[string]string, error) {
	if !ContainerNameRe.MatchString(nameOrID) {
		return nil, fmt.Errorf("invalid container name %q", nameOrID)
	}
	status, body, err := c.doRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(nameOrID)+"/json", 8*time.Second)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker inspect %s failed (HTTP %d): %s", nameOrID, status, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Mounts []struct {
			Type        string `json:"Type"`
			Source      string `json:"Source"`
			Destination string `json:"Destination"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(parsed.Mounts))
	for _, m := range parsed.Mounts {
		if m.Destination != "" && m.Source != "" {
			out[m.Destination] = m.Source
		}
	}
	return out, nil
}

// ContainerEnv returns environment variables configured on a container.
func (c *Client) ContainerEnv(ctx context.Context, nameOrID string) (map[string]string, error) {
	if !ContainerNameRe.MatchString(nameOrID) {
		return nil, fmt.Errorf("invalid container name %q", nameOrID)
	}
	status, body, err := c.doRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(nameOrID)+"/json", 8*time.Second)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker inspect %s failed (HTTP %d): %s", nameOrID, status, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Config struct {
			Env []string `json:"Env"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(parsed.Config.Env))
	for _, entry := range parsed.Config.Env {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out, nil
}

func (c *Client) doJSONRequest(ctx context.Context, method, path string, reqPayload any, timeout time.Duration) (int, []byte, error) {
	raw, err := json.Marshal(reqPayload)
	if err != nil {
		return 0, nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, "http://docker"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// ExecStream runs cmd inside containerName without a TTY and streams demultiplexed stdout/stderr directly to the writers.
func (c *Client) ExecStream(ctx context.Context, containerName string, cmd []string, stdout io.Writer, stderr io.Writer) error {
	if !ContainerNameRe.MatchString(containerName) {
		return fmt.Errorf("invalid container name %q", containerName)
	}
	if len(cmd) == 0 {
		return fmt.Errorf("exec command cannot be empty")
	}

	status, body, err := c.doJSONRequest(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerName)+"/exec", map[string]any{
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          false,
		"Cmd":          cmd,
	}, 10*time.Second)
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("docker exec create failed (HTTP %d): %s", status, strings.TrimSpace(string(body)))
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || strings.TrimSpace(created.ID) == "" {
		return fmt.Errorf("invalid docker exec create response")
	}

	startPayload, _ := json.Marshal(map[string]any{
		"Detach": false,
		"Tty":    false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/exec/"+url.PathEscape(created.ID)+"/start", bytes.NewReader(startPayload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("docker exec start failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	if err := demuxDockerStream(resp.Body, stdout, stderr); err != nil {
		return err
	}

	inspectStatus, inspectBody, err := c.doRequest(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", 5*time.Second)
	if err != nil {
		return err
	}
	if inspectStatus < 400 {
		var insp struct {
			ExitCode int `json:"ExitCode"`
		}
		if err := json.Unmarshal(inspectBody, &insp); err == nil && insp.ExitCode != 0 {
			return fmt.Errorf("exec exited with code %d", insp.ExitCode)
		}
	}
	return nil
}

// demuxDockerStream parses Docker's 8-byte multiplexed non-TTY stream headers with bounded copy buffers.
func demuxDockerStream(r io.Reader, stdout, stderr io.Writer) error {
	var hdr [8]byte
	buf := make([]byte, 32*1024)
	for {
		_, err := io.ReadFull(r, hdr[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		streamType := hdr[0]
		frameLen := int64(binary.BigEndian.Uint32(hdr[4:8]))
		var dst io.Writer
		switch streamType {
		case 1:
			dst = stdout
		case 2:
			dst = stderr
		default:
			dst = io.Discard
		}
		if dst == nil {
			dst = io.Discard
		}
		if frameLen > 0 {
			if _, cerr := io.CopyBuffer(dst, io.LimitReader(r, frameLen), buf); cerr != nil {
				return cerr
			}
		}
	}
}
