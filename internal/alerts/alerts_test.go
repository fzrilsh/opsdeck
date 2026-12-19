package alerts

import (
	"encoding/json"
	"testing"

	"opsdeck/internal/domain"
)

func TestComputeAlerts(t *testing.T) {
	unhealthy := "unhealthy"
	remote := &domain.RemoteServerInfo{
		Alias:     "neolite",
		Host:      "203.0.113.10",
		Port:      2222,
		Reachable: true,
		Docker: domain.DockerInventory{
			Target:    "remote",
			Reachable: true,
			Containers: []domain.DockerContainerInfo{
				{
					Name:   "infra-pkt-mail-relay-1",
					State:  "exited",
					Status: "Exited (0) About an hour ago",
					Health: &unhealthy, // even if stale health present, exited must be ignored
				},
				{
					Name:   "live-unhealthy",
					State:  "running",
					Status: "Up 2m (unhealthy)",
					Health: &unhealthy,
				},
			},
		},
		HostServices: []domain.HostServiceInfo{
			{ID: "daemon:tor", Name: "tor", Kind: "daemon", Status: "stopped", Detail: "Tor stopped"},
		},
	}

	pr := &domain.PrAutomationSummary{
		Reachable: true,
		Status:    json.RawMessage(`{"bot":{"running":false,"manualStop":false,"exitCode":1}}`),
	}

	out := Compute(nil, nil, remote, pr, true)
	ids := make(map[string]bool)
	for _, a := range out {
		ids[a.ID] = true
	}

	if ids["remote-container-infra-pkt-mail-relay-1"] {
		t.Fatal("exited container must not emit unhealthy alert")
	}
	if !ids["remote-container-live-unhealthy"] {
		t.Fatal("expected running unhealthy container alert")
	}
	if !ids["remote-service-tor"] {
		t.Fatal("expected tor stopped alert")
	}
	if !ids["prbot-stopped"] {
		t.Fatal("expected prbot stopped alert")
	}
}

func TestDiskFreeSpaceThresholds(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	find := func(items []domain.AlertItem, id string) (domain.AlertItem, bool) {
		for _, it := range items {
			if it.ID == id {
				return it, true
			}
		}
		return domain.AlertItem{}, false
	}

	// 8.4 GB free (even at 96% used) must NOT emit disk alert.
	localHealthy := &domain.LocalHostInfo{
		Disks: []domain.DiskInfo{{
			Mount:          "/",
			Label:          "Macintosh HD",
			TotalBytes:     228 * gib,
			UsedBytes:      219 * gib,
			AvailableBytes: 8*gib + 400*1024*1024,
			UsedPercent:    96.3,
		}},
	}
	remoteHealthy := &domain.RemoteServerInfo{
		Alias:     "neolite",
		Reachable: true,
		Disk: &domain.DiskInfo{
			Mount:          "/",
			Label:          "Root",
			TotalBytes:     58 * gib,
			UsedBytes:      50 * gib,
			AvailableBytes: 8 * gib,
			UsedPercent:    86,
		},
	}
	outHealthy := Compute(localHealthy, nil, remoteHealthy, nil, true)
	if _, ok := find(outHealthy, "local-disk-/"); ok {
		t.Fatalf("did not expect local disk alert with 8.4 GB free")
	}
	if _, ok := find(outHealthy, "remote-disk-high"); ok {
		t.Fatalf("did not expect remote disk alert with 8 GB free")
	}

	// 4.2 GB free -> warning; 1.5 GB free -> critical.
	localLow := &domain.LocalHostInfo{
		Disks: []domain.DiskInfo{{
			Mount:          "/",
			Label:          "Macintosh HD",
			TotalBytes:     228 * gib,
			UsedBytes:      224 * gib,
			AvailableBytes: 4*gib + 200*1024*1024,
			UsedPercent:    98.2,
		}},
	}
	remoteCrit := &domain.RemoteServerInfo{
		Alias:     "neolite",
		Reachable: true,
		Disk: &domain.DiskInfo{
			Mount:          "/",
			Label:          "Root",
			TotalBytes:     58 * gib,
			UsedBytes:      56 * gib,
			AvailableBytes: gib + gib/2,
			UsedPercent:    97.4,
		},
	}
	outLow := Compute(localLow, nil, remoteCrit, nil, true)
	locAlert, ok := find(outLow, "local-disk-/")
	if !ok || locAlert.Severity != "warning" {
		t.Fatalf("expected warning local disk alert for 4.2 GB free, got %+v ok=%v", locAlert, ok)
	}
	remAlert, ok := find(outLow, "remote-disk-high")
	if !ok || remAlert.Severity != "critical" {
		t.Fatalf("expected critical remote disk alert for 1.5 GB free, got %+v ok=%v", remAlert, ok)
	}
}

func TestComputeForDevicesPerDeviceRules(t *testing.T) {
	gib := uint64(1024 * 1024 * 1024)
	devices := []domain.ManagedDevice{
		{
			ID:              "workstation-off-no-alert",
			Name:            "Laptop",
			Kind:            "workstation",
			Online:          false,
			Enabled:         true,
			AlertOffline:    false,
			DiskThresholdGB: 5.0,
		},
		{
			ID:              "server-off-alert",
			Name:            "Worker VPS",
			Kind:            "server",
			Online:          false,
			Enabled:         true,
			AlertOffline:    true,
			DiskThresholdGB: 5.0,
		},
		{
			ID:              "disabled-node",
			Name:            "Disabled",
			Kind:            "server",
			Online:          false,
			Enabled:         false,
			AlertOffline:    true,
			DiskThresholdGB: 5.0,
		},
		{
			ID:              "win-pc",
			Name:            "Windows PC",
			Kind:            "workstation",
			OS:              "windows",
			Online:          true,
			Enabled:         true,
			AlertOffline:    false,
			DiskThresholdGB: 10.0,
			Host: &domain.LocalHostInfo{
				Disks: []domain.DiskInfo{{
					Mount:          "C:\\",
					Label:          "System (C:)",
					TotalBytes:     100 * gib,
					AvailableBytes: 7 * gib,
				}},
			},
		},
		{
			ID:              "win-muted-disk",
			Name:            "Muted Disk PC",
			Kind:            "workstation",
			OS:              "windows",
			Online:          true,
			Enabled:         true,
			AlertOffline:    false,
			DiskThresholdGB: 0,
			Host: &domain.LocalHostInfo{
				Disks: []domain.DiskInfo{{
					Mount:          "C:\\",
					Label:          "System (C:)",
					TotalBytes:     100 * gib,
					AvailableBytes: 1 * gib,
				}},
			},
		},
	}

	disabledPR := &domain.PrAutomationSummary{Enabled: false, Reachable: false}
	got := ComputeForDevices(devices, disabledPR)

	ids := make(map[string]domain.AlertItem)
	for _, a := range got {
		ids[a.ID] = a
	}
	if _, ok := ids["device-offline-workstation-off-no-alert"]; ok {
		t.Fatal("workstation with alertOffline=false must not alert when offline")
	}
	if _, ok := ids["device-offline-disabled-node"]; ok {
		t.Fatal("disabled device must not emit alerts")
	}
	if off, ok := ids["device-offline-server-off-alert"]; !ok || off.Link != "/?tab=devices&device=server-off-alert" {
		t.Fatalf("expected offline alert with device link, got %+v ok=%v", off, ok)
	}
	if dsk, ok := ids["device-disk-win-pc-C:\\"]; !ok || dsk.Severity != "warning" || dsk.Link != "/?tab=devices&device=win-pc" {
		t.Fatalf("expected custom 10GB disk warning for win-pc at 7GB free, got %+v ok=%v", dsk, ok)
	}
	if _, ok := ids["device-disk-win-muted-disk-C:\\"]; ok {
		t.Fatal("diskThresholdGb == 0 must disable low-disk alerts")
	}
	if _, ok := ids["prbot-unreachable"]; ok {
		t.Fatal("disabled PR Bot must not emit prbot-unreachable alert")
	}
}

func TestComputeForDevicesDockerUnreachablePolicy(t *testing.T) {
	errMsg := "Cannot connect to the Docker daemon"
	devices := []domain.ManagedDevice{
		{
			ID:        "macbook-pro",
			Name:      "MacBook Pro",
			Kind:      "workstation",
			OS:        "darwin",
			Transport: "agent",
			Online:    true,
			Enabled:   true,
			Docker: &domain.DockerInventory{
				Reachable: false,
				Error:     &errMsg,
			},
		},
		{
			ID:        "prod-vps",
			Name:      "Prod VPS",
			Kind:      "server",
			OS:        "linux",
			Transport: "ssh",
			Online:    true,
			Enabled:   true,
			Docker: &domain.DockerInventory{
				Reachable: false,
				Error:     &errMsg,
			},
		},
		{
			ID:        "local-hub",
			Name:      "Local Hub",
			Kind:      "hub",
			OS:        "linux",
			Transport: "local",
			Online:    true,
			Enabled:   true,
			Docker: &domain.DockerInventory{
				Reachable: false,
			},
		},
	}

	got := ComputeForDevices(devices, nil)
	byID := make(map[string]domain.AlertItem, len(got))
	for _, a := range got {
		byID[a.ID] = a
	}

	for _, a := range got {
		if a.DeviceID == "macbook-pro" {
			t.Fatalf("workstation with Docker unreachable must emit 0 alerts, got %+v", a)
		}
	}

	srvAlert, ok := byID["device-docker-unreachable-prod-vps"]
	if !ok {
		t.Fatal("expected Docker unreachable alert for server device")
	}
	if srvAlert.Severity != "warning" {
		t.Fatalf("expected warning severity for server Docker unreachable, got %q", srvAlert.Severity)
	}
	if srvAlert.Detail != errMsg {
		t.Fatalf("expected detail %q, got %q", errMsg, srvAlert.Detail)
	}

	hubAlert, ok := byID["device-docker-unreachable-local-hub"]
	if !ok || hubAlert.Severity != "warning" {
		t.Fatalf("expected warning Docker unreachable alert for local transport device, got %+v ok=%v", hubAlert, ok)
	}
}
