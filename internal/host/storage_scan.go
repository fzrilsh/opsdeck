package host

import (
	"context"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// StorageEntry describes a directory or file storage consumer.
type StorageEntry struct {
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	Type      string  `json:"type"` // "dir" | "file"
	SizeBytes uint64  `json:"sizeBytes"`
	SizeGB    float64 `json:"sizeGB"`
	Risk      string  `json:"risk,omitempty"`
	Note      string  `json:"note,omitempty"`
	Partial   bool    `json:"partial,omitempty"`
}

func BytesToGB(b uint64) float64 {
	const gb = 1024 * 1024 * 1024
	return math.Round((float64(b)/gb)*100) / 100
}

func allocatedFileBytes(info fs.FileInfo) uint64 {
	if info == nil {
		return 0
	}
	var logical uint64
	if info.Size() > 0 {
		logical = uint64(info.Size())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil && st.Blocks >= 0 {
		phys := uint64(st.Blocks) * 512
		if phys < logical {
			return phys
		}
	}
	return logical
}

// DirSizeBytes walks root (skipping symlinks and ignoring permission errors) up to maxDuration.
// Returns (bytes, partial) where partial is true if the context/budget timed out.
func DirSizeBytes(ctx context.Context, root string, maxDuration time.Duration) (uint64, bool) {
	info, err := os.Lstat(root)
	if err != nil {
		return 0, false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, false
	}
	if info.Mode().IsRegular() {
		return allocatedFileBytes(info), false
	}
	if !info.IsDir() {
		return 0, false
	}

	walkCtx := ctx
	var cancel context.CancelFunc
	if maxDuration > 0 {
		walkCtx, cancel = context.WithTimeout(ctx, maxDuration)
		defer cancel()
	}

	var total uint64
	partial := false
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkCtx.Err() != nil {
			partial = true
			return filepath.SkipAll
		}
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		total += allocatedFileBytes(fi)
		return nil
	})
	if walkCtx.Err() != nil {
		partial = true
	}
	return total, partial
}

// TopDirEntries scans direct children of dir, measures sizes within maxDuration, sorts descending
// by size, and returns up to topN entries (1..20). When displayPrefix is non-empty, entry Path uses
// filepath.Join(displayPrefix, name).
func TopDirEntries(ctx context.Context, dir, displayPrefix string, topN int, maxDuration time.Duration) ([]StorageEntry, bool) {
	if topN <= 0 {
		topN = 10
	}
	if topN > 20 {
		topN = 20
	}

	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}

	scanCtx := ctx
	var cancel context.CancelFunc
	if maxDuration > 0 {
		scanCtx, cancel = context.WithTimeout(ctx, maxDuration)
		defer cancel()
	}
	if displayPrefix == "" {
		displayPrefix = dir
	}

	results := make([]StorageEntry, 0, len(dirEntries))
	anyPartial := false
	perChildBudget := 2500 * time.Millisecond
	if maxDuration > 0 && maxDuration/2 < perChildBudget {
		perChildBudget = maxDuration / 2
	}

	for _, de := range dirEntries {
		if scanCtx.Err() != nil {
			anyPartial = true
			break
		}
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := de.Name()
		fullPath := filepath.Join(dir, name)
		shownPath := filepath.Join(displayPrefix, name)

		if de.IsDir() {
			sz, p := DirSizeBytes(scanCtx, fullPath, perChildBudget)
			if p {
				anyPartial = true
			}
			results = append(results, StorageEntry{
				Name:      name,
				Path:      shownPath,
				Type:      "dir",
				SizeBytes: sz,
				SizeGB:    BytesToGB(sz),
				Partial:   p,
			})
			continue
		}
		if de.Type().IsRegular() {
			fi, ierr := de.Info()
			if ierr != nil {
				continue
			}
			sz := allocatedFileBytes(fi)
			results = append(results, StorageEntry{
				Name:      name,
				Path:      shownPath,
				Type:      "file",
				SizeBytes: sz,
				SizeGB:    BytesToGB(sz),
			})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].SizeBytes != results[j].SizeBytes {
			return results[i].SizeBytes > results[j].SizeBytes
		}
		return results[i].Name < results[j].Name
	})

	if len(results) > topN {
		results = results[:topN]
	}
	return results, anyPartial
}
