//go:build linux

package host

import (
	"math"
	"syscall"

	"opsdeck/internal/domain"
)

func readRootDiskLinux() *domain.DiskInfo {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return nil
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	if total == 0 {
		return nil
	}
	avail := st.Bavail * bsize
	free := st.Bfree * bsize
	var used uint64
	if total > free {
		used = total - free
	}
	nonRootTotal := used + avail
	var usedPct float64
	if nonRootTotal > 0 {
		usedPct = math.Round((float64(used)/float64(nonRootTotal))*100)
	}
	return &domain.DiskInfo{
		Mount:          "/",
		Label:          "VPS Root",
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		UsedPercent:    usedPct,
	}
}
