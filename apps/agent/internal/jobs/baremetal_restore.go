// Restauración bare-metal en streaming directo al disco (sin directorio de
// staging intermedio): soporta S3, SMB2 y filesystem local/USB, múltiples
// discos mapeados, verificación SHA-256 física sin caché, poda de carpetas
// excluidas y ajustes post-escritura GPT/UEFI en Linux.
package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/diskresize"
	"github.com/juansoler/bdr/apps/agent/internal/image"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// DiscoveredManifest resume un manifiesto encontrado en un destino de
// almacenamiento durante una exploración Break-Glass (sin plano de control).
type DiscoveredManifest struct {
	ManifestKey string
	Manifest    pkgimg.Manifest
}

// DiscoverStorageManifests escanea un destino S3, SMB o filesystem local y
// devuelve los manifiestos de imagen completa (namespace "image/") y de VMs
// VMware (namespace "vm/", fases 6-10) ordenados del más reciente al más
// antiguo. Es la base del Break-Glass sin plano de control.
func DiscoverStorageManifests(ctx context.Context, creds *contracts.RepositoryCredentials) ([]DiscoveredManifest, error) {
	type scanResult struct {
		keys []string
		dest uploadDest
	}
	scan := func(ns string) (scanResult, error) {
		d, err := newUploadDest(ctx, creds, ns, "", "", 0)
		if err != nil {
			return scanResult{}, err
		}
		keys, err := d.listManifestKeys(ctx)
		if err != nil {
			return scanResult{}, fmt.Errorf("list manifests on the target: %w", err)
		}
		return scanResult{keys: keys, dest: d}, nil
	}
	scans := []scanResult{}
	if r, err := scan("image"); err == nil {
		scans = append(scans, r)
	} else {
		return nil, err
	}
	// Los puntos VMware viven bajo vm/<host>/<fecha>/: sin ellos el Break-Glass
	// perdería las VMs. Un destino sin puntos VMware no invalida el resto.
	if r, err := scan("vm"); err == nil {
		scans = append(scans, r)
	}

	type candidate struct {
		key  string
		dest uploadDest
	}
	var keys []candidate
	seen := map[string]bool{}
	for _, r := range scans {
		for _, k := range r.keys {
			// El listado de S3/SMB barre bajo el prefijo raíz del destino (todos
			// los namespaces a la vez) y el de filesystem solo su namespace:
			// sin deduplicación los manifiestos aparecerían por partida doble.
			if seen[k] {
				continue
			}
			seen[k] = true
			keys = append(keys, candidate{key: k, dest: r.dest})
		}
	}
	// Revisar primero las claves con ruta más reciente (backup/<host>/<fecha>/...).
	sort.Slice(keys, func(i, j int) bool { return keys[i].key > keys[j].key })
	const maxInspect = 120
	if len(keys) > maxInspect {
		keys = keys[:maxInspect]
	}
	var out []DiscoveredManifest
	for _, c := range keys {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw, rerr := c.dest.getManifest(ctx, c.key)
		if rerr != nil {
			continue
		}
		// Manifiestos legados (agentes <= 0.18.1) van sin agent_id: en un
		// rescate sin plano de control nadie puede rellenarlo, y descartarlos
		// dejaría el Break-Glass sin imágenes.
		m, perr := pkgimg.UnManifestForRestore(raw)
		if perr != nil || (m.Kind != "image" && m.Kind != "vm") {
			continue
		}
		out = append(out, DiscoveredManifest{ManifestKey: c.key, Manifest: *m})
	}
	sort.Slice(out, func(i, j int) bool {
		ti, _ := time.Parse(time.RFC3339, out[i].Manifest.CapturedAt)
		tj, _ := time.Parse(time.RFC3339, out[j].Manifest.CapturedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].ManifestKey > out[j].ManifestKey
	})
	return out, nil
}

// BareMetalDiskTarget vincula un disco del manifiesto con un dispositivo o
// archivo destino del equipo nuevo.
type BareMetalDiskTarget struct {
	DiskIndex   int
	TargetPath  string
	DeviceSize  int64 // >0 para dispositivos de bloque reales; valida capacidad suficiente
	ResizeMode  string
	CustomSizes map[int]int64
}

// BareMetalProgress informa del avance por fase y disco.
type BareMetalProgress struct {
	Phase        string // "writing" | "verifying" | "pruning" | "bootfix"
	DiskIndex    int
	TargetPath   string
	SegmentDone  int
	SegmentTotal int
	BytesDone    int64
	BytesTotal   int64
}

// BareMetalRestoreOptions configura una restauración bare-metal en streaming.
type BareMetalRestoreOptions struct {
	Credentials *contracts.RepositoryCredentials
	Manifest    pkgimg.Manifest
	Targets     []BareMetalDiskTarget
	Verify      bool // verificar SHA-256 físico releyendo sin caché (recomendado: true)
	// SkipVerify se consulta mientras se verifica cada disco: si devuelve
	// true, la verificación de ese disco se cancela y la restauración sigue
	// (el operador pulsó ESC en el asistente). Nil = no se puede omitir.
	SkipVerify func() bool
	// VerifySkipped, si no es nil, se invoca al omitir la verificación de un
	// disco, para reflejarlo en el resultado final.
	VerifySkipped func(diskIndex int)
	FixBoot       bool // ajustar GPT secundaria y entrada UEFI en Linux (recomendado en hardware real)
	Progress      func(BareMetalProgress)
	Warn          func(string)
}

// RestoreBareMetal descarga los segmentos directamente desde el destino y los
// escribe en su offset exacto sobre cada disco mapeado.
func RestoreBareMetal(ctx context.Context, opts BareMetalRestoreOptions) error {
	if err := opts.Manifest.VerifyStructure(); err != nil {
		return fmt.Errorf("invalid manifest: %w", err)
	}
	if len(opts.Targets) == 0 {
		return fmt.Errorf("no target disk selected")
	}

	diskByIdx := map[int]pkgimg.Disk{}
	for _, d := range opts.Manifest.Disks {
		diskByIdx[d.Index] = d
	}
	usedPaths := map[string]bool{}
	for _, t := range opts.Targets {
		clean := filepath.Clean(t.TargetPath)
		if clean == "" || clean == "." || clean == "/" {
			return fmt.Errorf("invalid target disk path: %q", t.TargetPath)
		}
		if usedPaths[clean] {
			return fmt.Errorf("device %s is assigned to more than one disk", clean)
		}
		usedPaths[clean] = true
		meta, ok := diskByIdx[t.DiskIndex]
		if !ok {
			return fmt.Errorf("disk %d does not exist in the manifest", t.DiskIndex)
		}
		if t.DeviceSize > 0 && meta.TotalBytes > 0 && t.DeviceSize < meta.TotalBytes && strings.TrimSpace(t.ResizeMode) == "" {
			return fmt.Errorf("target disk %s (%d bytes) is smaller than original disk %d (%d bytes)",
				t.TargetPath, t.DeviceSize, t.DiskIndex, meta.TotalBytes)
		}
	}

	dest, err := newUploadDest(ctx, opts.Credentials, "image", "", "", 0)
	if err != nil {
		return err
	}

	warn := opts.Warn
	if warn == nil {
		warn = func(string) {}
	}
	emit := func(p BareMetalProgress) {
		if opts.Progress != nil {
			opts.Progress(p)
		}
	}

	const zeroChunk = 4 << 20
	zeroBuf := make([]byte, zeroChunk)

	for _, target := range opts.Targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		meta := diskByIdx[target.DiskIndex]
		var streams []pkgimg.Stream
		var totalBytes int64
		for _, s := range opts.Manifest.Streams {
			if s.Disk != target.DiskIndex {
				continue
			}
			streams = append(streams, s)
			if s.Offset+s.Bytes > totalBytes {
				totalBytes = s.Offset + s.Bytes
			}
		}
		sort.Slice(streams, func(i, j int) bool { return streams[i].Offset < streams[j].Offset })
		if len(streams) == 0 {
			return fmt.Errorf("disk %d contains no segments in the manifest", target.DiskIndex)
		}

		// Si el disco destino difiere en tamaño y se pidió redimensionado (o es
		// más pequeño con estrategia configurada), montar el backup vía CoW/NBD
		// y ejecutar el planificador de particiones en vez de streaming raw.
		mode := strings.ToLower(strings.TrimSpace(target.ResizeMode))
		needsResize := mode != "" && target.DeviceSize > 0 && meta.TotalBytes > 0 &&
			(target.DeviceSize < meta.TotalBytes || (target.DeviceSize > meta.TotalBytes && mode != string(diskresize.CloneModeKeep)))
		if needsResize {
			if err := restoreDiskWithCoWResize(ctx, dest, target, meta, streams, totalBytes, opts, emit, warn); err != nil {
				return err
			}
			emit(BareMetalProgress{
				Phase:      "pruning",
				DiskIndex:  target.DiskIndex,
				TargetPath: target.TargetPath,
			})
			image.PruneExcludedPaths(ctx, target.TargetPath, opts.Manifest, target.DiskIndex, warn)
			continue
		}

		dst, err := os.OpenFile(target.TargetPath, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("open target disk %s: %w", target.TargetPath, err)
		}

		segHash := sha256.New()
		var written int64
		for i, s := range streams {
			if ctx.Err() != nil {
				_ = dst.Close()
				return ctx.Err()
			}
			if s.Zero {
				for off, rem := s.Offset, s.Bytes; rem > 0; {
					if ctx.Err() != nil {
						_ = dst.Close()
						return ctx.Err()
					}
					n := rem
					if n > zeroChunk {
						n = zeroChunk
					}
					if _, werr := dst.WriteAt(zeroBuf[:n], off); werr != nil {
						_ = dst.Close()
						return fmt.Errorf("disk %d (%s): write zero region at %s: %w",
							target.DiskIndex, target.TargetPath, s.Name, werr)
					}
					off += n
					rem -= n
				}
			} else {
				if s.Blob == "" {
					_ = dst.Close()
					return fmt.Errorf("segment %s has no object key in the manifest", s.Name)
				}
				n, cerr := copyStream(ctx, dest, s, dst, s.Bytes, segHash, warn)
				if cerr != nil {
					_ = dst.Close()
					return fmt.Errorf("disk %d (%s): segment %s: %w",
						target.DiskIndex, target.TargetPath, s.Name, cerr)
				}
				if n != s.Bytes {
					_ = dst.Close()
					return fmt.Errorf("disk %d (%s): segment %s incomplete (%d/%d bytes)",
						target.DiskIndex, target.TargetPath, s.Name, n, s.Bytes)
				}
				gotSHA := hex.EncodeToString(segHash.Sum(nil))
				if !strings.EqualFold(gotSHA, s.SHA256) {
					_ = dst.Close()
					return fmt.Errorf("disk %d (%s): SHA-256 of %s mismatch (%s != %s)",
						target.DiskIndex, target.TargetPath, s.Name, gotSHA, s.SHA256)
				}
			}
			written += s.Bytes
			emit(BareMetalProgress{
				Phase:        "writing",
				DiskIndex:    target.DiskIndex,
				TargetPath:   target.TargetPath,
				SegmentDone:  i + 1,
				SegmentTotal: len(streams),
				BytesDone:    written,
				BytesTotal:   totalBytes,
			})
		}

		if err := dst.Sync(); err != nil {
			_ = dst.Close()
			return fmt.Errorf("sync disk %s: %w", target.TargetPath, err)
		}
		if err := dst.Close(); err != nil {
			return fmt.Errorf("close disk %s: %w", target.TargetPath, err)
		}

		if opts.Verify {
			emit(BareMetalProgress{
				Phase:      "verifying",
				DiskIndex:  target.DiskIndex,
				TargetPath: target.TargetPath,
				BytesDone:  0,
				BytesTotal: totalBytes,
			})
			skipped, verr := verifyTargetDiskSkippable(ctx, target, totalBytes, opts)
			if skipped {
				if opts.VerifySkipped != nil {
					opts.VerifySkipped(target.DiskIndex)
				}
			} else if verr != nil {
				return verr
			}
		}

		emit(BareMetalProgress{
			Phase:      "pruning",
			DiskIndex:  target.DiskIndex,
			TargetPath: target.TargetPath,
		})
		image.PruneExcludedPaths(ctx, target.TargetPath, opts.Manifest, target.DiskIndex, warn)

		if opts.FixBoot && runtime.GOOS == "linux" {
			emit(BareMetalProgress{
				Phase:      "bootfix",
				DiskIndex:  target.DiskIndex,
				TargetPath: target.TargetPath,
			})
			postRestoreLinuxBootFix(ctx, target, meta, opts.Manifest, warn)
		}
	}
	return nil
}

// verifyTargetDiskSkippable ejecuta la verificación física SHA-256 de un disco
// permitiendo que el operador la omita (ESC en el asistente). Consulta
// SkipVerify antes de empezar y cada 100 ms durante el proceso: si el
// operador pide omitirla, cancela solo la verificación (no la restauración) y
// devuelve skipped=true. Un fallo real de verificación sigue siendo error.
func verifyTargetDiskSkippable(
	ctx context.Context,
	target BareMetalDiskTarget,
	totalBytes int64,
	opts BareMetalRestoreOptions,
) (skipped bool, err error) {
	emit := func(done, total int64) {
		if opts.Progress != nil {
			opts.Progress(BareMetalProgress{
				Phase:      "verifying",
				DiskIndex:  target.DiskIndex,
				TargetPath: target.TargetPath,
				BytesDone:  done,
				BytesTotal: total,
			})
		}
	}

	if opts.SkipVerify != nil && opts.SkipVerify() {
		if opts.Warn != nil {
			opts.Warn(fmt.Sprintf("SHA-256 verification skipped by the operator at %s", target.TargetPath))
		}
		return true, nil
	}

	vctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	if opts.SkipVerify != nil {
		go func() {
			t := time.NewTicker(100 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-stopWatch:
					return
				case <-vctx.Done():
					return
				case <-t.C:
					if opts.SkipVerify() {
						cancel()
						return
					}
				}
			}
		}()
	}

	verr := image.VerifyTargetDisk(vctx, target.TargetPath, opts.Manifest, target.DiskIndex, 0, emit)
	if verr == nil {
		return false, nil
	}
	// Cancelada por ESC (el contexto padre sigue vivo): omitida, no error.
	if errors.Is(verr, context.Canceled) && ctx.Err() == nil {
		if opts.Warn != nil {
			opts.Warn(fmt.Sprintf("SHA-256 verification skipped by the operator at %s", target.TargetPath))
		}
		return true, nil
	}
	return false, verr
}

// postRestoreLinuxBootFix reubica la cabecera GPT secundaria al final del
// dispositivo físico (cuando el disco nuevo es mayor que el original), fuerza
// al kernel a releer la tabla de particiones y, en equipos UEFI sin entrada de
// arranque registrada para la ESP restaurada, añade una entrada NVRAM best-effort.
func postRestoreLinuxBootFix(
	ctx context.Context,
	target BareMetalDiskTarget,
	disk pkgimg.Disk,
	manifest pkgimg.Manifest,
	warn func(string),
) {
	if strings.EqualFold(disk.Table, "gpt") && target.DeviceSize > disk.TotalBytes {
		if _, err := exec.LookPath("sgdisk"); err == nil {
			if out, err := runShortCmd(ctx, 20*time.Second, "sgdisk", "-e", target.TargetPath); err != nil {
				warn(fmt.Sprintf("warning: sgdisk -e on %s: %v (%s)", target.TargetPath, err, out))
			}
		}
	}
	if _, err := exec.LookPath("partprobe"); err == nil {
		_, _ = runShortCmd(ctx, 15*time.Second, "partprobe", target.TargetPath)
	} else if _, err := exec.LookPath("blockdev"); err == nil {
		_, _ = runShortCmd(ctx, 15*time.Second, "blockdev", "--rereadpt", target.TargetPath)
	}

	// Si el equipo nuevo arrancó en UEFI, asegurar una entrada NVRAM que
	// apunte al cargador que realmente existe dentro de la ESP restaurada
	// (no a una ruta fija, que no todas las distros instalan).
	fixUEFIBoot(ctx, target.TargetPath, disk, manifest, warn)
}

func runShortCmd(parent context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}
