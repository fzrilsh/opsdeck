package ports

import (
	"fmt"
	"sort"

	"opsdeck/internal/domain"
)

func isDatabaseContainerPort(port int) bool {
	switch port {
	case 5432, 3306, 6379, 27017:
		return true
	default:
		return false
	}
}

func BuildRegistry(localDocker domain.DockerInventory) []domain.PortEntry {
	seenPorts := make(map[int]bool, len(localDocker.Containers)+8)
	entries := make([]domain.PortEntry, 0, len(localDocker.Containers)+4)

	for _, c := range localDocker.Containers {
		for _, p := range c.Ports {
			if p.HostPort <= 0 || seenPorts[p.HostPort] {
				continue
			}
			seenPorts[p.HostPort] = true
			autoStart := "no"
			if c.RestartPolicy == "unless-stopped" || c.RestartPolicy == "always" {
				autoStart = "yes"
			}
			status := "stopped"
			if c.State == "running" {
				status = "running"
			}
			cName := c.Name
			entries = append(entries, domain.PortEntry{
				Port:          p.HostPort,
				Protocol:      p.Protocol,
				Project:       c.Project,
				Service:       c.Service,
				ContainerName: &cName,
				BindAddress:   p.HostIP,
				AutoStart:     autoStart,
				Status:        status,
				OpenableHttp:  p.Protocol == "tcp" && !isDatabaseContainerPort(p.ContainerPort),
				Path:          "/",
				Note:          fmt.Sprintf("Detected on container %s (%d/%s)", c.Name, p.ContainerPort, p.Protocol),
			})
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Port < entries[j].Port
	})
	return entries
}

func BuildServerRegistry(sshPort int, dockerInv domain.DockerInventory, hostServices []domain.HostServiceInfo) []domain.PortEntry {
	seenPorts := make(map[int]bool, 16)
	entries := make([]domain.PortEntry, 0, 12)

	for _, c := range dockerInv.Containers {
		for _, p := range c.Ports {
			if p.HostPort <= 0 || seenPorts[p.HostPort] {
				continue
			}
			seenPorts[p.HostPort] = true
			autoStart := "no"
			if c.RestartPolicy == "unless-stopped" || c.RestartPolicy == "always" {
				autoStart = "yes"
			}
			status := "stopped"
			if c.State == "running" {
				status = "running"
			}
			cName := c.Name
			entries = append(entries, domain.PortEntry{
				Port:          p.HostPort,
				Protocol:      p.Protocol,
				Project:       c.Project,
				Service:       c.Service,
				ContainerName: &cName,
				BindAddress:   p.HostIP,
				AutoStart:     autoStart,
				Status:        status,
				OpenableHttp:  false,
				Path:          "",
				Note:          fmt.Sprintf("Docker host-published (%d/%s)", p.ContainerPort, p.Protocol),
			})
		}
	}

	serviceStatus := make(map[string]string, len(hostServices))
	for _, svc := range hostServices {
		serviceStatus[svc.ID] = svc.Status
	}

	addNative := func(port int, bindAddr, project, service, status, note string) {
		if port <= 0 || seenPorts[port] {
			return
		}
		seenPorts[port] = true
		entries = append(entries, domain.PortEntry{
			Port:          port,
			Protocol:      "tcp",
			Project:       project,
			Service:       service,
			ContainerName: nil,
			BindAddress:   bindAddr,
			AutoStart:     "native",
			Status:        status,
			OpenableHttp:  false,
			Path:          "",
			Note:          note,
		})
	}

	if sshPort > 0 {
		addNative(sshPort, "0.0.0.0", "system", "sshd", "running", "OpenSSH server (key auth)")
	}
	if st, ok := serviceStatus["daemon:adb"]; ok {
		adbStatus := "stopped"
		if st == "running" {
			adbStatus = "running"
		}
		addNative(5037, "127.0.0.1", "host", "adb", adbStatus, "Android Debug Bridge daemon")
	}
	if st, ok := serviceStatus["daemon:tor"]; ok {
		torStatus := "stopped"
		if st == "running" {
			torStatus = "running"
		}
		addNative(9050, "172.17.0.1", "host", "tor (SOCKS5)", torStatus, "Local Tor SOCKS5 proxy")
		addNative(9051, "172.17.0.1", "host", "tor (Control)", torStatus, "Tor control port")
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Port < entries[j].Port
	})
	return entries
}
