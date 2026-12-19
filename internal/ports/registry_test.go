package ports

import (
	"testing"

	"opsdeck/internal/domain"
)

func TestBuildRegistryDynamicOnly(t *testing.T) {
	empty := BuildRegistry(domain.DockerInventory{Target: "local", Reachable: true})
	if len(empty) != 0 {
		t.Fatalf("expected 0 ports for empty Docker inventory, got %d: %+v", len(empty), empty)
	}

	dockerInv := domain.DockerInventory{
		Target:    "local",
		Reachable: true,
		Containers: []domain.DockerContainerInfo{
			{
				Name:          "app-db-1",
				Project:       "app",
				Service:       "db",
				State:         "running",
				RestartPolicy: "unless-stopped",
				Ports: []domain.PortBindingInfo{
					{HostIP: "127.0.0.1", HostPort: 5432, ContainerPort: 5432, Protocol: "tcp"},
				},
			},
			{
				Name:          "app-web-1",
				Project:       "app",
				Service:       "web",
				State:         "running",
				RestartPolicy: "no",
				Ports: []domain.PortBindingInfo{
					{HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
					{HostIP: "0.0.0.0", HostPort: 0, ContainerPort: 81, Protocol: "tcp"},
				},
			},
		},
	}

	got := BuildRegistry(dockerInv)
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(got), got)
	}
	if got[0].Port != 5432 || got[0].OpenableHttp || got[0].AutoStart != "yes" {
		t.Fatalf("unexpected DB port entry: %+v", got[0])
	}
	if got[1].Port != 8080 || !got[1].OpenableHttp || got[1].AutoStart != "no" {
		t.Fatalf("unexpected HTTP port entry: %+v", got[1])
	}
}

func TestBuildServerRegistry(t *testing.T) {
	dockerInv := domain.DockerInventory{
		Target:    "remote",
		Reachable: true,
		Containers: []domain.DockerContainerInfo{
			{
				Name:          "custom-web",
				Project:       "custom",
				Service:       "web",
				State:         "running",
				RestartPolicy: "unless-stopped",
				Ports: []domain.PortBindingInfo{
					{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
				},
			},
		},
	}
	hostServices := []domain.HostServiceInfo{
		{ID: "daemon:tor", Status: "running"},
		{ID: "daemon:adb", Status: "stopped"},
	}

	got := BuildServerRegistry(2222, dockerInv, hostServices)
	if len(got) != 5 {
		t.Fatalf("expected 5 entries, got %d", len(got))
	}
	// Sorted ascending: 2222, 5037, 8080, 9050, 9051
	wantPorts := []int{2222, 5037, 8080, 9050, 9051}
	for i, wp := range wantPorts {
		if got[i].Port != wp {
			t.Fatalf("index %d: got port %d, want %d", i, got[i].Port, wp)
		}
	}
	if got[1].Status != "stopped" || got[3].Status != "running" {
		t.Fatalf("unexpected native status mapping: adb=%s tor=%s", got[1].Status, got[3].Status)
	}

	// Without daemon:adb or daemon:tor, no phantom native ports should be emitted.
	minimal := BuildServerRegistry(2222, dockerInv, nil)
	if len(minimal) != 2 {
		t.Fatalf("expected 2 entries without tor/adb services, got %d: %+v", len(minimal), minimal)
	}
	if minimal[0].Port != 2222 || minimal[1].Port != 8080 {
		t.Fatalf("unexpected minimal server entries: %+v", minimal)
	}
}
