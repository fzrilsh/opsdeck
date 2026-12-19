//go:build !linux

package main

func sysUptimeSeconds() (float64, bool) {
	return 0, false
}
