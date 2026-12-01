//go:build !windows

package jobs

import (
	"context"
	"fmt"
	"os"
	"strings"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

// CleanupOrphanVSSShadows es no-op fuera de Windows.
func CleanupOrphanVSSShadows(_ string, _ *logging.Logger) {}

// openDiskCaptureSource abre el dispositivo de bloque físico en plataformas no
// Windows y anota en Partition.ExcludedPaths cualquier exclusión Unix que caiga
// bajo el punto de montaje de una partición conocida para su limpieza al
// restaurar.
func openDiskCaptureSource(_ context.Context, _ string, disk *pkgimg.Disk, excludes []string, log *logging.Logger, _ func(string)) (diskCaptureHandle, error) {
	f, err := os.Open(disk.DevicePath)
	if err != nil {
		return diskCaptureHandle{}, &CodeError{
			Code:    "E_IMAGE_OPEN",
			Message: fmt.Sprintf("disco %d (%s): %v", disk.Index, disk.DevicePath, err),
		}
	}
	if len(excludes) > 0 {
		for _, ex := range excludes {
			if !strings.HasPrefix(ex, "/") {
				continue
			}
			// Asigna la exclusión a la partición con el punto de montaje más específico.
			bestIdx := -1
			bestLen := -1
			bestRel := ""
			for i := range disk.Partitions {
				mp := strings.TrimSpace(disk.Partitions[i].MountPoint)
				if mp == "" {
					continue
				}
				if rel, ok := matchVolumeExclude(ex, []string{mp}, false); ok && len(mp) > bestLen {
					bestIdx = i
					bestLen = len(mp)
					bestRel = rel
				}
			}
			if bestIdx >= 0 {
				disk.Partitions[bestIdx].ExcludedPaths = appendUniqueString(disk.Partitions[bestIdx].ExcludedPaths, bestRel)
				logDebugOrInfo(log, "exclusión registrada para poda en restauración", "exclude", ex, "partition", disk.Partitions[bestIdx].Index, "rel", bestRel)
			}
		}
	}
	return diskCaptureHandle{
		Reader:              f,
		Close:               f.Close,
		Mode:                pkgimg.ModeRawDisk,
		Consistency:         "crash_consistent",
		UnallocatedCaptured: true,
	}, nil
}
