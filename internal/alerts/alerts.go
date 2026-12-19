package alerts

import (
	"encoding/json"
	"fmt"
	"strings"

	"opsdeck/internal/domain"
)

const (
	gibBytes          uint64 = 1024 * 1024 * 1024
	diskWarnFreeBytes uint64 = 5 * gibBytes
	diskCritFreeBytes uint64 = 2 * gibBytes
)

func computePrAlerts(prSummary *domain.PrAutomationSummary) []domain.AlertItem {
	if prSummary == nil {
		return nil
	}
	alerts := make([]domain.AlertItem, 0)
	const prLink = "/?tab=prbot"

	if prSummary.SessionExpired {
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-session-expired",
			Severity: "warning",
			Source:   "prbot",
			Title:    "PR Automation session expired",
			Detail:   "Sign in again on the PR Bot tab to restore monitoring and controls.",
			Link:     prLink,
		})
		return alerts
	}
	if !prSummary.Reachable {
		detail := "Failed to reach PR Automation service."
		if prSummary.Error != nil && *prSummary.Error != "" {
			detail = *prSummary.Error
		}
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-unreachable",
			Severity: "critical",
			Source:   "prbot",
			Title:    "PR Automation unreachable",
			Detail:   detail,
			Link:     prLink,
		})
		return alerts
	}
	if len(prSummary.Status) == 0 || string(prSummary.Status) == "null" {
		return alerts
	}

	var st struct {
		Bot *struct {
			Running    bool    `json:"running"`
			ManualStop bool    `json:"manualStop"`
			LastError  *string `json:"lastError"`
			ExitCode   *int    `json:"exitCode"`
		} `json:"bot"`
		Surfing *struct {
			CaptchaWaiting int     `json:"captchaWaiting"`
			LastError      *string `json:"lastError"`
		} `json:"surfing"`
		Accounts *struct {
			Items []struct {
				ID        string  `json:"id"`
				Name      string  `json:"name"`
				LoggedOut bool    `json:"loggedOut"`
				IgIssue   *string `json:"igIssue"`
				Analytics *struct {
					Blocked     bool `json:"blocked"`
					RateLimited bool `json:"rateLimited"`
				} `json:"analytics"`
			} `json:"items"`
		} `json:"accounts"`
	}
	if json.Unmarshal(prSummary.Status, &st) != nil {
		return alerts
	}

	if st.Bot != nil && !st.Bot.Running && !st.Bot.ManualStop {
		detail := "Bot is not running."
		if st.Bot.LastError != nil && *st.Bot.LastError != "" {
			detail = *st.Bot.LastError
		} else if st.Bot.ExitCode != nil {
			detail = fmt.Sprintf("Exit code %d", *st.Bot.ExitCode)
		}
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-stopped",
			Severity: "critical",
			Source:   "prbot",
			Title:    "PR Bot stopped unexpectedly",
			Detail:   detail,
			Link:     prLink,
		})
	} else if st.Bot != nil && st.Bot.LastError != nil && *st.Bot.LastError != "" {
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-error",
			Severity: "critical",
			Source:   "prbot",
			Title:    "PR Bot reported an error",
			Detail:   *st.Bot.LastError,
			Link:     prLink,
		})
	}

	if st.Surfing != nil && st.Surfing.LastError != nil && *st.Surfing.LastError != "" {
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-surf-error",
			Severity: "warning",
			Source:   "prbot",
			Title:    "PR Surfing runner error",
			Detail:   *st.Surfing.LastError,
			Link:     prLink,
		})
	}
	if st.Surfing != nil && st.Surfing.CaptchaWaiting > 0 {
		alerts = append(alerts, domain.AlertItem{
			ID:       "prbot-surf-captcha",
			Severity: "warning",
			Source:   "prbot",
			Title:    "PR Surfing waiting for captcha",
			Detail:   fmt.Sprintf("%d account(s) need captcha resolution.", st.Surfing.CaptchaWaiting),
			Link:     prLink,
		})
	}

	if st.Accounts != nil {
		for _, acc := range st.Accounts.Items {
			label := acc.Name
			if label == "" {
				label = acc.ID
			}
			if label == "" {
				label = "Account"
			}
			if acc.LoggedOut {
				alerts = append(alerts, domain.AlertItem{
					ID:       "prbot-acc-logout-" + label,
					Severity: "critical",
					Source:   "prbot",
					Title:    fmt.Sprintf("PR Bot account %s logged out", label),
					Detail:   "Account session needs re-authentication.",
					Link:     prLink,
				})
			}
			if acc.IgIssue != nil && *acc.IgIssue != "" {
				alerts = append(alerts, domain.AlertItem{
					ID:       "prbot-acc-ig-" + label,
					Severity: "warning",
					Source:   "prbot",
					Title:    fmt.Sprintf("Instagram issue on %s", label),
					Detail:   *acc.IgIssue,
					Link:     prLink,
				})
			}
			if acc.Analytics != nil {
				if acc.Analytics.Blocked {
					alerts = append(alerts, domain.AlertItem{
						ID:       "prbot-acc-blocked-" + label,
						Severity: "warning",
						Source:   "prbot",
						Title:    fmt.Sprintf("PR Bot %s temporarily blocked", label),
						Detail:   "Instagram action cooldown is active.",
						Link:     prLink,
					})
				} else if acc.Analytics.RateLimited {
					alerts = append(alerts, domain.AlertItem{
						ID:       "prbot-acc-ratelimit-" + label,
						Severity: "warning",
						Source:   "prbot",
						Title:    fmt.Sprintf("PR Bot %s rate-limited", label),
						Detail:   "Waiting for rate limit window to clear.",
						Link:     prLink,
					})
				}
			}
		}
	}
	return alerts
}

// ComputeForDevices computes dynamic per-device alerts across all registered ManagedDevices.
func ComputeForDevices(devices []domain.ManagedDevice, prSummary *domain.PrAutomationSummary) []domain.AlertItem {
	out := make([]domain.AlertItem, 0)

	for _, dev := range devices {
		if !dev.Enabled {
			continue
		}
		link := "/?tab=devices&device=" + dev.ID
		name := dev.Name
		if name == "" {
			name = dev.ID
		}

		if !dev.Online {
			if dev.AlertOffline {
				out = append(out, domain.AlertItem{
					ID:       "device-offline-" + dev.ID,
					Severity: "critical",
					Source:   "device",
					Title:    fmt.Sprintf("%s is offline", name),
					Detail:   fmt.Sprintf("Device %s (%s) is unreachable.", name, dev.Kind),
					DeviceID: dev.ID,
					Link:     link,
				})
			}
			continue
		}

		threshGB := dev.DiskThresholdGB
		if threshGB < 0 {
			threshGB = 5.0
		}
		warnBytes := uint64(threshGB * float64(gibBytes))
		critBytes := diskCritFreeBytes
		if warnBytes > 0 && critBytes > warnBytes {
			critBytes = warnBytes / 2
		}

		checkDisk := func(d domain.DiskInfo) {
			if threshGB == 0 {
				return
			}
			if d.TotalBytes > 0 && d.AvailableBytes < warnBytes {
				sev := "warning"
				if d.AvailableBytes < critBytes {
					sev = "critical"
				}
				freeGB := float64(d.AvailableBytes) / float64(gibBytes)
				totalGB := float64(d.TotalBytes) / float64(gibBytes)
				out = append(out, domain.AlertItem{
					ID:       "device-disk-" + dev.ID + "-" + d.Mount,
					Severity: sev,
					Source:   "device",
					Title:    fmt.Sprintf("%s storage %s low (%.1f GB free)", name, d.Label, freeGB),
					Detail:   fmt.Sprintf("%s on %s has %.1f GB free out of %.0f GB (threshold %.1f GB).", d.Mount, name, freeGB, totalGB, threshGB),
					DeviceID: dev.ID,
					Link:     link,
				})
			}
		}

		if dev.Host != nil {
			warnRAM := 88.0
			if dev.Kind == "server" {
				warnRAM = 80.0
			}
			if dev.Host.MemoryUsedPercent >= warnRAM {
				sev := "warning"
				if dev.Kind == "server" && dev.Host.MemoryUsedPercent >= 90 {
					sev = "critical"
				}
				out = append(out, domain.AlertItem{
					ID:       "device-ram-" + dev.ID,
					Severity: sev,
					Source:   "device",
					Title:    fmt.Sprintf("%s RAM at %.1f%%", name, dev.Host.MemoryUsedPercent),
					Detail:   fmt.Sprintf("%s memory usage exceeded %.0f%%.", name, warnRAM),
					DeviceID: dev.ID,
					Link:     link,
				})
			}

			for _, d := range dev.Host.Disks {
				checkDisk(d)
			}
		} else if dev.Standby != nil {
			if dev.Standby.MemoryUsedPercent >= 90 {
				out = append(out, domain.AlertItem{
					ID:       "device-ram-" + dev.ID,
					Severity: "warning",
					Source:   "device",
					Title:    fmt.Sprintf("%s RAM at %.1f%%", name, dev.Standby.MemoryUsedPercent),
					Detail:   fmt.Sprintf("%s memory usage exceeded 90%%.", name),
					DeviceID: dev.ID,
					Link:     link,
				})
			}
			if dev.Standby.Storage != nil {
				checkDisk(*dev.Standby.Storage)
			}
		}

		if dev.Docker != nil {
			if (dev.Kind == "server" || dev.Transport == "local") && !dev.Docker.Reachable {
				detail := "Check Docker socket."
				if dev.Docker.Error != nil && *dev.Docker.Error != "" {
					detail = *dev.Docker.Error
				}
				out = append(out, domain.AlertItem{
					ID:       "device-docker-unreachable-" + dev.ID,
					Severity: "warning",
					Source:   "device",
					Title:    fmt.Sprintf("%s Docker daemon unreachable", name),
					Detail:   detail,
					DeviceID: dev.ID,
					Link:     link,
				})
			}
			for _, c := range dev.Docker.Containers {
				isUnhealthy := c.State == "running" && c.Health != nil && *c.Health == "unhealthy"
				if isUnhealthy || c.State == "restarting" {
					reason := c.State
					if isUnhealthy {
						reason = "unhealthy"
					}
					out = append(out, domain.AlertItem{
						ID:       "device-container-" + dev.ID + "-" + c.Name,
						Severity: "critical",
						Source:   "device",
						Title:    fmt.Sprintf("%s container %s is %s", name, c.Name, reason),
						Detail:   c.Status,
						DeviceID: dev.ID,
						Link:     link,
					})
				}
			}
		}

		for _, svc := range dev.HostServices {
			if svc.ID == "daemon:tor" && svc.Status == "stopped" {
				out = append(out, domain.AlertItem{
					ID:       "device-service-" + dev.ID + "-tor",
					Severity: "critical",
					Source:   "device",
					Title:    fmt.Sprintf("%s Tor daemon is stopped", name),
					Detail:   svc.Detail,
					DeviceID: dev.ID,
					Link:     link,
				})
			}
		}
	}

	if prSummary != nil && prSummary.Enabled {
		out = append(out, computePrAlerts(prSummary)...)
	}
	return out
}

func Compute(
	localHost *domain.LocalHostInfo,
	localDocker *domain.DockerInventory,
	remote *domain.RemoteServerInfo,
	prSummary *domain.PrAutomationSummary,
	macAgentConnected bool,
) []domain.AlertItem {
	alerts := make([]domain.AlertItem, 0)

	if localHost != nil && macAgentConnected {
		if localHost.MemoryUsedPercent >= 88 {
			alerts = append(alerts, domain.AlertItem{
				ID:       "local-ram-high",
				Severity: "warning",
				Source:   "local",
				Title:    fmt.Sprintf("Local memory pressure (%.1f%%)", localHost.MemoryUsedPercent),
				Detail:   "MacBook Pro RAM usage exceeded 88%.",
				DeviceID: "macbook",
				Link:     "/?tab=devices&device=macbook",
			})
		}
		for _, d := range localHost.Disks {
			if d.TotalBytes > 0 && d.AvailableBytes < diskWarnFreeBytes {
				sev := "warning"
				if d.AvailableBytes < diskCritFreeBytes {
					sev = "critical"
				}
				freeGB := float64(d.AvailableBytes) / float64(gibBytes)
				totalGB := float64(d.TotalBytes) / float64(gibBytes)
				alerts = append(alerts, domain.AlertItem{
					ID:       "local-disk-" + d.Mount,
					Severity: sev,
					Source:   "local",
					Title:    fmt.Sprintf("Storage %s low (%.1f GB free)", d.Label, freeGB),
					Detail:   fmt.Sprintf("%s has %.1f GB free out of %.0f GB.", d.Mount, freeGB, totalGB),
					DeviceID: "macbook",
					Link:     "/?tab=devices&device=macbook",
				})
			}
		}
	}

	if localDocker != nil && macAgentConnected {
		for _, c := range localDocker.Containers {
			isUnhealthy := c.State == "running" && c.Health != nil && *c.Health == "unhealthy"
			if isUnhealthy || c.State == "restarting" {
				reason := c.State
				if isUnhealthy {
					reason = "unhealthy"
				}
				alerts = append(alerts, domain.AlertItem{
					ID:       "local-container-" + c.Name,
					Severity: "critical",
					Source:   "docker",
					Title:    fmt.Sprintf("Local container %s is %s", c.Name, reason),
					Detail:   c.Status,
					DeviceID: "macbook",
					Link:     "/?tab=devices&device=macbook",
				})
			}
		}
	}

	if remote != nil {
		devID := strings.TrimSpace(remote.Alias)
		if devID == "" {
			devID = "neolite"
		}
		remLink := "/?tab=devices&device=" + devID
		if !remote.Reachable {
			detail := fmt.Sprintf("Unable to reach %s:%d", remote.Host, remote.Port)
			if remote.Error != nil && *remote.Error != "" {
				detail = *remote.Error
			}
			alerts = append(alerts, domain.AlertItem{
				ID:       "remote-ssh-unreachable",
				Severity: "critical",
				Source:   "server",
				Title:    fmt.Sprintf("VPS %s unreachable via SSH", remote.Alias),
				Detail:   detail,
				DeviceID: devID,
				Link:     remLink,
			})
		} else {
			if remote.MemoryUsedPercent != nil && *remote.MemoryUsedPercent >= 80 {
				sev := "warning"
				if *remote.MemoryUsedPercent >= 90 {
					sev = "critical"
				}
				alerts = append(alerts, domain.AlertItem{
					ID:       "remote-ram-high",
					Severity: sev,
					Source:   "server",
					Title:    fmt.Sprintf("%s RAM at %.1f%%", remote.Alias, *remote.MemoryUsedPercent),
					Detail:   "2 GB VPS memory usage is above 80%.",
					DeviceID: devID,
					Link:     remLink,
				})
			}
			if remote.SwapUsedPercent != nil && *remote.SwapUsedPercent >= 50 {
				alerts = append(alerts, domain.AlertItem{
					ID:       "remote-swap-high",
					Severity: "warning",
					Source:   "server",
					Title:    fmt.Sprintf("%s Swap at %.1f%%", remote.Alias, *remote.SwapUsedPercent),
					Detail:   "High swap activity may slow containers.",
					DeviceID: devID,
					Link:     remLink,
				})
			}
			if remote.Disk != nil && remote.Disk.TotalBytes > 0 && remote.Disk.AvailableBytes < diskWarnFreeBytes {
				sev := "warning"
				if remote.Disk.AvailableBytes < diskCritFreeBytes {
					sev = "critical"
				}
				freeGB := float64(remote.Disk.AvailableBytes) / float64(gibBytes)
				totalGB := float64(remote.Disk.TotalBytes) / float64(gibBytes)
				alerts = append(alerts, domain.AlertItem{
					ID:       "remote-disk-high",
					Severity: sev,
					Source:   "server",
					Title:    fmt.Sprintf("%s storage low (%.1f GB free)", remote.Alias, freeGB),
					Detail:   fmt.Sprintf("Root storage has %.1f GB free out of %.0f GB.", freeGB, totalGB),
					DeviceID: devID,
					Link:     remLink,
				})
			}
			for _, c := range remote.Docker.Containers {
				isUnhealthy := c.State == "running" && c.Health != nil && *c.Health == "unhealthy"
				if isUnhealthy || c.State == "restarting" {
					reason := c.State
					if isUnhealthy {
						reason = "unhealthy"
					}
					alerts = append(alerts, domain.AlertItem{
						ID:       "remote-container-" + c.Name,
						Severity: "critical",
						Source:   "server",
						Title:    fmt.Sprintf("%s container %s is %s", remote.Alias, c.Name, reason),
						Detail:   c.Status,
						DeviceID: devID,
						Link:     remLink,
					})
				}
			}
			for _, svc := range remote.HostServices {
				if svc.ID == "daemon:tor" && svc.Status == "stopped" {
					alerts = append(alerts, domain.AlertItem{
						ID:       "remote-service-tor",
						Severity: "critical",
						Source:   "server",
						Title:    fmt.Sprintf("%s Tor daemon is stopped", remote.Alias),
						Detail:   svc.Detail,
						DeviceID: devID,
						Link:     remLink,
					})
				}
			}
		}
	}

	alerts = append(alerts, computePrAlerts(prSummary)...)
	return alerts
}
