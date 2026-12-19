//go:build linux

package main

import "syscall"

func sysUptimeSeconds() (float64, bool) {
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return 0, false
	}
	if info.Uptime <= 0 {
		return 0, false
	}
	return float64(info.Uptime), true
}
