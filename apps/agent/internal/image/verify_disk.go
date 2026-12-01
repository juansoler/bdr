package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/integrity"
)

// VerifyTargetDisk relee físicamente el disco/archivo destino (descartando la
// caché de páginas del SO) y verifica bit a bit que:
//   - cada stream de datos coincide con su SHA-256 en el manifiesto,
//   - cada stream Zero contiene exclusivamente bytes 0x00,
//   - el hash lineal completo del disco coincide con Disk.SHA256 (si existe y
//     el dispositivo tiene al menos TotalBytes).
func VerifyTargetDisk(
	ctx context.Context,
	targetPath string,
	manifest pkgimg.Manifest,
	diskIndex int,
	maxBytes int64,
	progress func(done, total int64),
) error {
	f, err := os.Open(targetPath)
	if err != nil {
		return fmt.Errorf("abrir destino para verificar %s: %w", targetPath, err)
	}
	defer f.Close()

	var streams []pkgimg.Stream
	var expectedEnd int64
	for _, s := range manifest.Streams {
		if s.Disk != diskIndex {
			continue
		}
		streams = append(streams, s)
		if s.Offset+s.Bytes > expectedEnd {
			expectedEnd = s.Offset + s.Bytes
		}
	}
	sort.Slice(streams, func(i, j int) bool {
		return streams[i].Offset < streams[j].Offset
	})

	var diskMeta *pkgimg.Disk
	for i := range manifest.Disks {
		if manifest.Disks[i].Index == diskIndex {
			diskMeta = &manifest.Disks[i]
			break
		}
	}
	totalToCheck := expectedEnd
	if maxBytes > 0 && maxBytes < totalToCheck {
		totalToCheck = maxBytes
	}
	if totalToCheck > 0 {
		integrity.DropFileCache(f, 0, totalToCheck)
	}

	const chunkSize = 4 << 20
	buf := make([]byte, chunkSize)
	diskHasher := sha256.New()
	var checked int64

	for _, s := range streams {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if maxBytes > 0 && s.Offset >= maxBytes {
			continue
		}
		readLen := s.Bytes
		if maxBytes > 0 && s.Offset+readLen > maxBytes {
			readLen = maxBytes - s.Offset
		}

		segHasher := sha256.New()
		var off int64
		for off < readLen {
			// La verificación de un disco grande puede durar horas: se
			// atiende la cancelación (ESC del asistente o Ctrl+C) en cada
			// bloque de 4 MiB, no solo al cambiar de segmento.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			want := readLen - off
			if want > int64(len(buf)) {
				want = int64(len(buf))
			}
			n, rerr := f.ReadAt(buf[:want], s.Offset+off)
			if n > 0 {
				slice := buf[:n]
				if s.Zero {
					if idx := firstNonZero(slice); idx >= 0 {
						return fmt.Errorf("verificación física fallida en %s (offset %d): se esperaba 0x00, encontrado 0x%02x",
							s.Name, s.Offset+off+int64(idx), slice[idx])
					}
				} else {
					segHasher.Write(slice)
				}
				diskHasher.Write(slice)
				off += int64(n)
			}
			if rerr != nil && rerr != io.EOF {
				return fmt.Errorf("verificación física: leer %s en offset %d: %w", s.Name, s.Offset+off, rerr)
			}
			if n == 0 {
				return fmt.Errorf("verificación física: lectura corta en %s (%d/%d bytes)", s.Name, off, readLen)
			}
		}

		if !s.Zero && readLen == s.Bytes && s.SHA256 != "" {
			got := hex.EncodeToString(segHasher.Sum(nil))
			if !strings.EqualFold(got, s.SHA256) {
				return fmt.Errorf("verificación física fallida en %s: SHA-256 en disco (%s) ≠ manifiesto (%s)",
					s.Name, got, s.SHA256)
			}
		}
		checked += readLen
		if progress != nil {
			progress(checked, totalToCheck)
		}
	}

	if diskMeta != nil && diskMeta.SHA256 != "" && (maxBytes <= 0 || maxBytes >= diskMeta.TotalBytes) {
		gotDisk := hex.EncodeToString(diskHasher.Sum(nil))
		if !strings.EqualFold(gotDisk, diskMeta.SHA256) {
			return fmt.Errorf("verificación física del disco %d fallida: SHA-256 global (%s) ≠ manifiesto (%s)",
				diskIndex, gotDisk, diskMeta.SHA256)
		}
	}
	return nil
}

func firstNonZero(b []byte) int {
	for i, v := range b {
		if v != 0 {
			return i
		}
	}
	return -1
}
