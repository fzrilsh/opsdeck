//go:build darwin

package main

import (
	"context"
	"encoding/json"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/domain"
	"opsdeck/internal/host"
	"opsdeck/internal/ports"
)

func collectPlatformTelemetry(ctx context.Context, a *agentClient) (domain.LocalHostInfo, domain.DockerInventory, []domain.PortEntry, []domain.HostServiceInfo) {
	var localHost domain.LocalHostInfo
	var localDocker domain.DockerInventory

	done := make(chan struct{}, 2)
	go func() {
		localHost = host.CollectLocalHostMac(ctx, a.cfg.TailscaleBin)
		done <- struct{}{}
	}()
	go func() {
		localDocker = a.dockerClient.Collect(ctx, "local")
		done <- struct{}{}
	}()
	<-done
	<-done

	portList := ports.BuildRegistry(localDocker)
	return localHost, localDocker, portList, nil
}

func platformCapabilities(a *agentClient, ttsReady, vncReady bool) []string {
	caps := []string{"telemetry", "ports", "terminal", "docker", "shell", "desktopControl"}
	if vncReady {
		caps = append(caps, "vnc")
	}
	if ttsReady {
		caps = append(caps, "tts")
	}
	return caps
}

func handlePlatformDockerCommand(ctx context.Context, a *agentClient, kind, name string, action domain.ContainerAction, tail int) (any, error) {
	switch kind {
	case "docker_action":
		if err := a.dockerClient.Control(ctx, name, action); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "docker_logs":
		logs, err := a.dockerClient.Logs(ctx, name, tail)
		if err != nil {
			return nil, err
		}
		return map[string]string{"logs": logs}, nil
	default:
		return nil, nil
	}
}

func platformToolSpecs(r *localToolRunner) []agenthub.RemoteToolSpec {
	specs := r.macToolSpecs()
	// Append universal cross-platform tool aliases alongside existing mac_* tools.
	specs = append(specs,
		agenthub.RemoteToolSpec{
			Name:                 "run_shell",
			Description:          "Run a shell command on this macOS device (/bin/zsh -c). Alias of mac_run_shell. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"command": {"type": "string", "description": "Shell command to run"},
					"cwd": {"type": "string", "description": "Optional working directory path"}
				},
				"required": ["command"]
			}`),
		},
		agenthub.RemoteToolSpec{
			Name:                 "open_app_or_url",
			Description:          "Open an application name, file/folder path, or URL on this macOS device. Alias of mac_open_app_or_url. Requires user confirmation.",
			RequiresConfirmation: true,
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"target": {"type": "string", "description": "App name, URL, or file/folder path to open"},
					"wait_until_ready": {"type": "boolean", "description": "Wait for the target app window to appear (default true)"},
					"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 30) to wait"}
				},
				"required": ["target"]
			}`),
		},
		agenthub.RemoteToolSpec{
			Name:        "take_screenshot",
			Description: "Capture the current screen as a JPEG attachment for chat display. Alias of mac_take_screenshot.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"wait_for_app": {"type": "string", "description": "Optional app name or bundle ID to wait for before capturing"},
					"wait_timeout_seconds": {"type": "integer", "description": "Max seconds (3-45, default 25) to wait"},
					"delay_seconds": {"type": "integer", "description": "Optional delay in seconds (0-30, default 0) before capturing"},
					"display": {"type": "integer", "description": "Optional display number (1-4, default 1)"},
					"caption": {"type": "string", "description": "Optional caption describing what was captured"}
				}
			}`),
		},
		agenthub.RemoteToolSpec{
			Name:        "get_storage_breakdown",
			Description: "Inspect detailed disk usage breakdown (volumes, Docker reclaimable space, caches, and top directories) on this macOS device.",
			ParametersSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"path": {"type": "string", "description": "Optional directory path to drill down into top largest entries"},
					"top_n": {"type": "integer", "description": "Number of top entries to return in drill-down mode (1-20, default 10)"}
				}
			}`),
		},
	)
	return specs
}

func platformExecuteTool(ctx context.Context, r *localToolRunner, toolName string, rawArgs json.RawMessage) (string, error) {
	switch toolName {
	case "run_shell":
		return r.runMacShell(ctx, rawArgs)
	case "open_app_or_url":
		return r.openTarget(ctx, rawArgs)
	case "take_screenshot":
		return r.takeScreenshot(ctx, rawArgs)
	case "get_storage_breakdown", "__mac_storage_breakdown":
		return r.storageBreakdown(ctx, rawArgs)
	default:
		return r.executeMacTool(ctx, toolName, rawArgs)
	}
}
