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
	"strconv"
	"strings"
	"time"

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
// devuelve los manifiestos de imagen completa (y VM) ordenados del más reciente
// al más antiguo.
func DiscoverStorageManifests(ctx context.Context, creds *contracts.RepositoryCredentials) ([]DiscoveredManifest, error) {
	dest, err := newUploadDest(ctx, creds, "image", "", "", 0)
	if err != nil {
		return nil, err
	}
	keys, err := dest.listManifestKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("listar manifiestos en el destino: %w", err)
	}
	// Revisar primero las claves con ruta más reciente (backup/<host>/<fecha>/...).
	sort.Slice(keys, func(i, j int) bool { return keys[i] > keys[j] })
	const maxInspect = 120
	if len(keys) > maxInspect {
		keys = keys[:maxInspect]
	}
	var out []DiscoveredManifest
	for _, key := range keys {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw, rerr := dest.getManifest(ctx, key)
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
		out = append(out, DiscoveredManifest{ManifestKey: key, Manifest: *m})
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
	DiskIndex  int
	TargetPath string
	DeviceSize int64 // >0 para dispositivos de bloque reales; valida capacidad suficiente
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
		return fmt.Errorf("manifiesto inválido: %w", err)
	}
	if len(opts.Targets) == 0 {
		return fmt.Errorf("no se ha seleccionado ningún disco destino")
	}

	diskByIdx := map[int]pkgimg.Disk{}
	for _, d := range opts.Manifest.Disks {
		diskByIdx[d.Index] = d
	}
	usedPaths := map[string]bool{}
	for _, t := range opts.Targets {
		clean := filepath.Clean(t.TargetPath)
		if clean == "" || clean == "." || clean == "/" {
			return fmt.Errorf("ruta de disco destino inválida: %q", t.TargetPath)
		}
		if usedPaths[clean] {
			return fmt.Errorf("el dispositivo %s está asignado a más de un disco", clean)
		}
		usedPaths[clean] = true
		meta, ok := diskByIdx[t.DiskIndex]
		if !ok {
			return fmt.Errorf("el disco %d no existe en el manifiesto", t.DiskIndex)
		}
		if t.DeviceSize > 0 && meta.TotalBytes > 0 && t.DeviceSize < meta.TotalBytes {
			return fmt.Errorf("el disco destino %s (%d bytes) es menor que el disco %d original (%d bytes)",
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
			return fmt.Errorf("el disco %d no contiene segmentos en el manifiesto", target.DiskIndex)
		}

		dst, err := os.OpenFile(target.TargetPath, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("abrir disco destino %s: %w", target.TargetPath, err)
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
						return fmt.Errorf("disco %d (%s): escribir región cero en %s: %w",
							target.DiskIndex, target.TargetPath, s.Name, werr)
					}
					off += n
					rem -= n
				}
			} else {
				if s.Blob == "" {
					_ = dst.Close()
					return fmt.Errorf("segmento %s sin clave de objeto en el manifiesto", s.Name)
				}
				n, cerr := copyStream(ctx, dest, s, dst, s.Bytes, segHash, warn)
				if cerr != nil {
					_ = dst.Close()
					return fmt.Errorf("disco %d (%s): segmento %s: %w",
						target.DiskIndex, target.TargetPath, s.Name, cerr)
				}
				if n != s.Bytes {
					_ = dst.Close()
					return fmt.Errorf("disco %d (%s): segmento %s incompleto (%d/%d bytes)",
						target.DiskIndex, target.TargetPath, s.Name, n, s.Bytes)
				}
				gotSHA := hex.EncodeToString(segHash.Sum(nil))
				if !strings.EqualFold(gotSHA, s.SHA256) {
					_ = dst.Close()
					return fmt.Errorf("disco %d (%s): SHA-256 de %s no coincide (%s ≠ %s)",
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
			return fmt.Errorf("sincronizar disco %s: %w", target.TargetPath, err)
		}
		if err := dst.Close(); err != nil {
			return fmt.Errorf("cerrar disco %s: %w", target.TargetPath, err)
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
			opts.Warn(fmt.Sprintf("verificación SHA-256 omitida por el operador en %s", target.TargetPath))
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
			opts.Warn(fmt.Sprintf("verificación SHA-256 omitida por el operador en %s", target.TargetPath))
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
				warn(fmt.Sprintf("aviso: sgdisk -e sobre %s: %v (%s)", target.TargetPath, err, out))
			}
		}
	}
	if _, err := exec.LookPath("partprobe"); err == nil {
		_, _ = runShortCmd(ctx, 15*time.Second, "partprobe", target.TargetPath)
	} else if _, err := exec.LookPath("blockdev"); err == nil {
		_, _ = runShortCmd(ctx, 15*time.Second, "blockdev", "--rereadpt", target.TargetPath)
	}

	// Si el equipo nuevo arrancó en UEFI y este es el disco de sistema con ESP,
	// asegurar una entrada UEFI NVRAM si el cargador estándar está presente.
	if _, err := os.Stat("/sys/firmware/efi"); err != nil {
		return
	}
	if _, err := exec.LookPath("efibootmgr"); err != nil {
		return
	}
	espIndex := 0
	for i, p := range disk.Partitions {
		if p.Role == pkgimg.RoleESP {
			if p.Index > 0 {
				espIndex = p.Index
			} else {
				espIndex = i + 1
			}
			break
		}
	}
	if espIndex <= 0 {
		return
	}
	loader := `\EFI\BOOT\BOOTX64.EFI`
	label := "BDR Restored OS"
	if strings.EqualFold(manifest.Host.OSFamily, "windows") {
		loader = `\EFI\Microsoft\Boot\bootmgfw.efi`
		label = "Windows Boot Manager"
	}
	if existing, err := runShortCmd(ctx, 10*time.Second, "efibootmgr", "-v"); err == nil {
		if strings.Contains(strings.ToLower(existing), strings.ToLower(label)) {
			return
		}
	}
	if out, err := runShortCmd(ctx, 15*time.Second, "efibootmgr", "--create",
		"--disk", target.TargetPath,
		"--part", strconv.Itoa(espIndex),
		"--label", label,
		"--loader", loader); err != nil {
		warn(fmt.Sprintf("aviso: no se pudo registrar entrada NVRAM UEFI automática (%v: %s); la placa usará el cargador fallback de la ESP", err, out))
	}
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
