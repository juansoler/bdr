package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// PruneExcludedPaths limpia el contenido interior de las carpetas excluidas
// registradas en las particiones de un disco restaurado (conservando cada
// carpeta raíz vacía con sus permisos/ACLs originales).
//
// Debe invocarse DESPUÉS de VerifyTargetDisk para que la verificación SHA-256
// bit a bit compruebe primero la imagen exacta sellada en el manifiesto.
// Si el entorno de rescate no dispone de soporte para montar el sistema de
// archivos (p. ej. initramfs mínimo sin ntfs3/ntfs-3g), emite un aviso en warn
// y no falla la restauración: los clústeres de datos ya están a 0x00 y el SO
// arranca igualmente.
func PruneExcludedPaths(
	ctx context.Context,
	targetPath string,
	manifest pkgimg.Manifest,
	diskIndex int,
	warn func(string),
) {
	var disk *pkgimg.Disk
	for i := range manifest.Disks {
		if manifest.Disks[i].Index == diskIndex {
			disk = &manifest.Disks[i]
			break
		}
	}
	if disk == nil {
		return
	}

	hasExcludes := false
	for _, p := range disk.Partitions {
		if len(p.ExcludedPaths) > 0 && p.Size > 0 {
			hasExcludes = true
			break
		}
	}
	if !hasExcludes {
		return
	}

	if runtime.GOOS != "linux" {
		emitWarn(warn, fmt.Sprintf("poda post-restauración omitida en %s: el sistema arrancará con los bloques excluidos a cero", runtime.GOOS))
		return
	}

	for _, part := range disk.Partitions {
		if len(part.ExcludedPaths) == 0 || part.Size <= 0 {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if err := pruneLinuxPartition(ctx, targetPath, part); err != nil {
			emitWarn(warn, fmt.Sprintf("aviso: disco %d partición %d: no se pudo podar metadatos de rutas excluidas (%v); los datos ya están a cero y el SO arrancará con normalidad",
				diskIndex, part.Index, err))
		}
	}
}

func emitWarn(warn func(string), msg string) {
	if warn != nil && msg != "" {
		warn(msg)
	}
}

func pruneLinuxPartition(ctx context.Context, targetPath string, part pkgimg.Partition) error {
	loopDev, err := attachLoopSlice(ctx, targetPath, part.Offset, part.Size)
	if err != nil {
		return fmt.Errorf("losetup: %w", err)
	}
	defer detachLoopSlice(loopDev)

	mntDir, err := os.MkdirTemp("", "bdr-prune-*")
	if err != nil {
		return fmt.Errorf("mkdir temp: %w", err)
	}
	defer os.RemoveAll(mntDir)

	if err := mountPartitionForPrune(ctx, loopDev, mntDir, part.Filesystem); err != nil {
		return err
	}
	defer unmountPruneDir(mntDir)

	for _, rel := range part.ExcludedPaths {
		if err := EmptyExcludedDirectory(mntDir, rel); err != nil {
			return fmt.Errorf("limpiar %s: %w", rel, err)
		}
	}
	_ = runCmdTimeout(ctx, 30*time.Second, "sync")
	return nil
}

// attachLoopSlice asocia la partición (offset/tamaño) al primer dispositivo
// loop libre. Se admiten util-linux y el losetup de busybox de la ISO de
// rescate, que no entiende --sizelimit ni --show.
func attachLoopSlice(ctx context.Context, targetPath string, offset, size int64) (string, error) {
	off := strconv.FormatInt(offset, 10)
	siz := strconv.FormatInt(size, 10)
	for _, args := range [][]string{
		{"--offset", off, "--sizelimit", siz, "--find", "--show", targetPath},
		{"--offset", off, "--find", "--show", targetPath},
	} {
		out, err := runCmdOutput(ctx, 30*time.Second, "losetup", args...)
		if err != nil {
			continue
		}
		if dev := firstLoopDevicePath(out); dev != "" {
			return dev, nil
		}
	}

	out, err := runCmdOutput(ctx, 10*time.Second, "losetup", "-f")
	if err != nil {
		return "", fmt.Errorf("losetup -f: %w", err)
	}
	loop := firstLoopDevicePath(out)
	if loop == "" {
		return "", fmt.Errorf("losetup -f no devolvió dispositivo (%q)", strings.TrimSpace(out))
	}
	if out, err := runCmdOutput(ctx, 30*time.Second, "losetup", "-o", off, loop, targetPath); err != nil {
		return "", fmt.Errorf("losetup -o %s %s %s: %w (%s)", off, loop, targetPath, err, strings.TrimSpace(out))
	}
	return loop, nil
}

func firstLoopDevicePath(out string) string {
	for _, f := range strings.Fields(out) {
		if strings.HasPrefix(f, "/dev/loop") {
			return strings.TrimSpace(f)
		}
	}
	return ""
}

func detachLoopSlice(loopDev string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = runCmdTimeout(ctx, 15*time.Second, "losetup", "-d", loopDev)
}

func mountPartitionForPrune(ctx context.Context, loopDev, mntDir, fsType string) error {
	fs := strings.ToLower(strings.TrimSpace(fsType))
	if fs == "" || fs == "ntfs" {
		// Asegurar módulos del kernel en entornos live minimalistas (Alpine ISO).
		_ = runCmdTimeout(ctx, 10*time.Second, "modprobe", "ntfs3")
		_ = runCmdTimeout(ctx, 10*time.Second, "modprobe", "fuse")

		var errs []string
		// 1. Driver nativo ntfs3 del kernel Linux (Debian 12/13, Proxmox 8/9, Alpine).
		// "force" permite montar volúmenes con bit dirty heredado de una sombra en vivo.
		if err := runCmdTimeout(ctx, 30*time.Second, "mount", "-t", "ntfs3", "-o", "rw,force,noatime", loopDev, mntDir); err == nil {
			return nil
		} else {
			errs = append(errs, "ntfs3: "+err.Error())
		}
		// 2. Fallback FUSE ntfs-3g invocado directamente (sin depender de /sbin/mount.ntfs-3g).
		if err := runCmdTimeout(ctx, 30*time.Second, "ntfs-3g", "-o", "rw,remove_hiberfile", loopDev, mntDir); err == nil {
			return nil
		} else {
			errs = append(errs, "ntfs-3g(remove_hiberfile): "+err.Error())
		}
		if err := runCmdTimeout(ctx, 30*time.Second, "ntfs-3g", "-o", "rw", loopDev, mntDir); err == nil {
			return nil
		} else {
			errs = append(errs, "ntfs-3g: "+err.Error())
		}
		if err := runCmdTimeout(ctx, 30*time.Second, "mount", "-t", "ntfs-3g", "-o", "rw,remove_hiberfile", loopDev, mntDir); err == nil {
			return nil
		} else {
			errs = append(errs, "mount.ntfs-3g: "+err.Error())
		}
		return fmt.Errorf("no se pudo montar NTFS (%s)", strings.Join(errs, "; "))
	}
	return runCmdTimeout(ctx, 30*time.Second, "mount", "-o", "rw", loopDev, mntDir)
}

func unmountPruneDir(mntDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := runCmdTimeout(ctx, 20*time.Second, "umount", mntDir); err != nil {
		_ = runCmdTimeout(ctx, 10*time.Second, "umount", "-l", mntDir)
	}
}

func runCmdTimeout(parent context.Context, timeout time.Duration, name string, args ...string) error {
	_, err := runCmdOutput(parent, timeout, name, args...)
	return err
}

func runCmdOutput(parent context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s: %s", name, msg)
	}
	return stdout.String(), nil
}

// EmptyExcludedDirectory vacía de forma segura todos los elementos dentro de
// rootMount + relSlash conservando el directorio raíz excluido vacío (con sus
// ACLs y metadatos originales). Verifica componente a componente con Lstat que
// ningún symlink intermedio en el volumen restaurado pueda escapar de rootMount.
func EmptyExcludedDirectory(rootMount, relSlash string) error {
	trimmed := strings.TrimSpace(relSlash)
	if trimmed == "" {
		return nil
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	if !strings.HasPrefix(norm, "/") {
		norm = "/" + norm
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." || seg == "." {
			return fmt.Errorf("ruta excluida insegura: %q", relSlash)
		}
	}
	cleanRel := path.Clean(norm)
	if cleanRel == "/" || cleanRel == "." {
		return fmt.Errorf("no se permite vaciar la raíz del volumen")
	}

	parts := strings.Split(strings.TrimPrefix(cleanRel, "/"), "/")
	cur := rootMount
	for i, comp := range parts {
		if comp == "" {
			continue
		}
		// Búsqueda insensible a mayúsculas sobre el directorio actual para cubrir
		// sistemas de archivos Windows montados desde Linux con sensibilidad variable.
		actualName, found, err := findEntryCaseInsensitive(cur, comp)
		if err != nil {
			return err
		}
		if !found {
			return nil // la ruta excluida no existía en el volumen capturado
		}
		next := filepath.Join(cur, actualName)
		fi, lerr := os.Lstat(next)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return nil
			}
			return lerr
		}
		// Seguridad: nunca atravesar symlinks/reparse points del volumen huésped.
		if fi.Mode()&os.ModeSymlink != 0 {
			if i == len(parts)-1 {
				return os.Remove(next)
			}
			return nil
		}
		if !fi.IsDir() {
			if i == len(parts)-1 {
				return os.Remove(next)
			}
			return nil
		}
		cur = next
	}

	// Vacía el contenido interior conservando el propio directorio cur intacto.
	entries, err := os.ReadDir(cur)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		child := filepath.Join(cur, ent.Name())
		if rerr := os.RemoveAll(child); rerr != nil {
			return rerr
		}
	}
	return nil
}

func findEntryCaseInsensitive(dir, want string) (string, bool, error) {
	// Intento exacto rápido primero.
	if _, err := os.Lstat(filepath.Join(dir, want)); err == nil {
		return want, true, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), want) {
			return e.Name(), true, nil
		}
	}
	return "", false, nil
}
