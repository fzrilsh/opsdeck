//go:build !linux

package host

import "opsdeck/internal/domain"

func readRootDiskLinux() *domain.DiskInfo {
	return nil
}
