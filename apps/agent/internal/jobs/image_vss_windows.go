//go:build windows

package jobs

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"

	"golang.org/x/sys/windows"
)

const (
	ioctlVolumeGetVolumeDiskExtents = 0x00560000
	fsctlGetNtfsVolumeData          = 0x00090064
	fsctlGetVolumeBitmap            = 0x0009006F
	fsctlGetRetrievalPointers       = 0x00090073

	errorFVELockedVolume = windows.Errno(0x80310000)
	activeShadowsRelPath = "state/active-shadows.json"
)

var (
	modKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procFindFirstStreamW = modKernel32.NewProc("FindFirstStreamW")
	procFindNextStreamW  = modKernel32.NewProc("FindNextStreamW")
)

type winFindStreamData struct {
	StreamSize int64
	StreamName [windows.MAX_PATH + 36]uint16
}

type winVolumeInfo struct {
	VolumeGUID  string // \\?\Volume{GUID}\
	DevicePath  string // \\?\Volume{GUID} (sin barra final)
	DiskNumber  int
	StartOffset int64
	ExtentLen   int64
	Filesystem  string
	Label       string
	MountPoints []string
}

type vssShadowRecord struct {
	ID           string `json:"id"`
	DeviceObject string `json:"device_object"`
	Volume       string `json:"volume,omitempty"`
}

// handleReaderAt envuelve un windows.Handle abierto de solo lectura para usar
// Overlapped en ReadFile de forma segura y sin depender del puntero de archivo.
type handleReaderAt struct {
	h windows.Handle
}

func (r *handleReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var ov windows.Overlapped
	ov.Offset = uint32(uint64(off))
	ov.OffsetHigh = uint32(uint64(off) >> 32)
	var done uint32
	err := windows.ReadFile(r.h, p, &done, &ov)
	if err != nil {
		if errors.Is(err, windows.ERROR_HANDLE_EOF) {
			return int(done), io.EOF
		}
		return int(done), err
	}
	return int(done), nil
}

func (r *handleReaderAt) Close() error {
	if r.h == 0 || r.h == windows.InvalidHandle {
		return nil
	}
	err := windows.CloseHandle(r.h)
	r.h = windows.InvalidHandle
	return err
}

// CleanupOrphanVSSShadows elimina instantáneas VSS huérfanas que hayan quedado
// registradas si un proceso anterior del agente murió a mitad de captura.
func CleanupOrphanVSSShadows(dataDir string, log *logging.Logger) {
	if dataDir == "" {
		return
	}
	stateFile := filepath.Join(dataDir, filepath.FromSlash(activeShadowsRelPath))
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return
	}
	var records []vssShadowRecord
	if err := json.Unmarshal(raw, &records); err == nil {
		for _, rec := range records {
			if rec.ID != "" {
				if derr := deleteVSSShadowCopy(rec.ID); derr != nil && log != nil {
					log.Warn("could not clean orphaned VSS shadow", "shadow_id", rec.ID, "error", derr.Error())
				} else if log != nil {
					log.Info("orphaned VSS shadow removed", "shadow_id", rec.ID)
				}
			}
		}
	}
	_ = os.Remove(stateFile)
}

func saveActiveShadows(dataDir string, records []vssShadowRecord) {
	if dataDir == "" {
		return
	}
	stateFile := filepath.Join(dataDir, filepath.FromSlash(activeShadowsRelPath))
	if len(records) == 0 {
		_ = os.Remove(stateFile)
		return
	}
	_ = os.MkdirAll(filepath.Dir(stateFile), 0o700)
	if b, err := json.Marshal(records); err == nil {
		_ = os.WriteFile(stateFile, b, 0o600)
	}
}

// openDiskCaptureSource prepara la captura VSS por volúmenes en Windows:
// sombrea las particiones NTFS del disco, construye la máscara de clústeres
// (omitiendo clústeres libres, pagefile/hiberfil/swapfile y las carpetas de
// excludes) y devuelve un compositeDiskReader que lee GPT/ESP/MSR/Recovery en
// crudo y los volúmenes NTFS desde su instantánea VSS.
func openDiskCaptureSource(
	ctx context.Context,
	dataDir string,
	disk *pkgimg.Disk,
	excludes []string,
	log *logging.Logger,
	progress func(string),
) (diskCaptureHandle, error) {
	enableBackupPrivilege()

	rawHandle, err := openRawBlockRead(disk.DevicePath)
	if err != nil {
		return diskCaptureHandle{}, &CodeError{
			Code:    "E_IMAGE_OPEN",
			Message: fmt.Sprintf("disk %d (%s): %v", disk.Index, disk.DevicePath, err),
		}
	}
	rawReader := &handleReaderAt{h: rawHandle}

	vols := enumerateWindowsSingleExtentVolumes(disk.Index)
	var activeShadows []vssShadowRecord
	var regions []shadowPartitionRegion
	var totalExcludedBytes int64
	matchedExcludes := make(map[string]bool)

	cleanupAll := func() error {
		var firstErr error
		for _, reg := range regions {
			if reg.closer != nil {
				if cerr := reg.closer.Close(); cerr != nil && firstErr == nil {
					firstErr = cerr
				}
			}
		}
		if cerr := rawReader.Close(); cerr != nil && firstErr == nil {
			firstErr = cerr
		}
		for _, sc := range activeShadows {
			if derr := deleteVSSShadowCopy(sc.ID); derr != nil && log != nil {
				log.Warn("warning deleting VSS shadow", "shadow_id", sc.ID, "error", derr.Error())
			}
		}
		saveActiveShadows(dataDir, nil)
		return firstErr
	}

	for pi := range disk.Partitions {
		if ctx.Err() != nil {
			_ = cleanupAll()
			return diskCaptureHandle{}, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		part := &disk.Partitions[pi]
		// ESP, MSR y WinRE no soportan Win32_ShadowCopy (decisión G01): se leen en crudo.
		if part.Role == pkgimg.RoleESP || part.Role == pkgimg.RoleMSR || part.Role == pkgimg.RoleRecovery {
			continue
		}
		vol, ok := findMatchingVolume(vols, disk.Index, part.Offset, part.Size)
		if !ok {
			continue
		}
		if vol.Label != "" && part.FSLabel == "" {
			part.FSLabel = vol.Label
		}
		if vol.Filesystem != "" {
			part.Filesystem = strings.ToLower(vol.Filesystem)
		}
		if len(vol.MountPoints) > 0 && part.MountPoint == "" {
			part.MountPoint = vol.MountPoints[0]
		}
		for _, mp := range vol.MountPoints {
			if strings.EqualFold(strings.TrimRight(mp, `\`), "C:") {
				part.Role = pkgimg.RoleOS
				break
			}
		}

		// Comprueba si el volumen está bloqueado por BitLocker antes de sombrear.
		if locked, lerr := isVolumeBitLockerLocked(vol.DevicePath); locked {
			_ = cleanupAll()
			return diskCaptureHandle{}, &CodeError{
				Code:    "E_BITLOCKER_LOCKED",
				Message: fmt.Sprintf("volume %s (disk %d partition %d) is locked by BitLocker (%v)", displayVolumeName(vol), disk.Index, part.Index, lerr),
			}
		}

		if !strings.EqualFold(vol.Filesystem, "NTFS") && !strings.EqualFold(vol.Filesystem, "ReFS") {
			continue
		}

		if progress != nil {
			progress(fmt.Sprintf("creating VSS snapshot of %s (disk %d)", displayVolumeName(vol), disk.Index))
		}
		sc, serr := createVSSShadowCopy(ctx, vol.VolumeGUID)
		if serr != nil {
			_ = cleanupAll()
			return diskCaptureHandle{}, &CodeError{
				Code:    "E_VSS_CREATE",
				Message: fmt.Sprintf("could not create the VSS snapshot of %s: %v", displayVolumeName(vol), serr),
			}
		}
		activeShadows = append(activeShadows, sc)
		saveActiveShadows(dataDir, activeShadows)

		shHandle, oerr := openRawBlockRead(sc.DeviceObject)
		if oerr != nil {
			_ = cleanupAll()
			return diskCaptureHandle{}, &CodeError{
				Code:    "E_VSS_CREATE",
				Message: fmt.Sprintf("abrir dispositivo de sombra %s: %v", sc.DeviceObject, oerr),
			}
		}
		shReader := &handleReaderAt{h: shHandle}

		var mask *clusterMask
		if strings.EqualFold(vol.Filesystem, "NTFS") {
			m, merr := buildNTFSShadowMask(ctx, shHandle, sc.DeviceObject, part.Size, vol.MountPoints, excludes, part, matchedExcludes, log, progress)
			if merr != nil {
				msg := fmt.Sprintf("warning: incomplete NTFS cluster map on %s (%v); continuing with a conservative mask", displayVolumeName(vol), merr)
				if progress != nil {
					progress(msg)
				}
				if log != nil {
					log.Warn("could not build the complete NTFS cluster map; using a conservative mask",
						"volume", displayVolumeName(vol), "error", merr.Error())
				}
			}
			mask = m
			if mask != nil {
				totalExcludedBytes += mask.excludedBytes
			}
		}

		regions = append(regions, shadowPartitionRegion{
			offset: part.Offset,
			size:   part.Size,
			reader: shReader,
			closer: shReader,
			mask:   mask,
		})
	}

	if len(regions) == 0 {
		// Disco sin volúmenes NTFS/ReFS (p. ej. disco crudo secundario sin formato Windows): captura cruda.
		return diskCaptureHandle{
			Reader:              rawReader,
			Close:               cleanupAll,
			Mode:                pkgimg.ModeRawDisk,
			Consistency:         "crash_consistent",
			UnallocatedCaptured: true,
		}, nil
	}

	for _, ex := range excludes {
		if !matchedExcludes[strings.ToLower(strings.TrimSpace(ex))] && progress != nil {
			progress(fmt.Sprintf("warning: exclusion %q did not match any mounted volume on disk %d", ex, disk.Index))
		}
	}

	comp := newCompositeDiskReader(rawReader, nil, disk.TotalBytes, regions)
	return diskCaptureHandle{
		Reader:              comp,
		Close:               cleanupAll,
		Mode:                pkgimg.ModeVSSVolumes,
		Consistency:         "app_consistent",
		UnallocatedCaptured: false,
		ExcludedBytes:       totalExcludedBytes,
	}, nil
}

func openRawBlockRead(devicePath string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(devicePath)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
}

func isVolumeBitLockerLocked(volDeviceNoSlash string) (bool, error) {
	h, err := openRawBlockRead(volDeviceNoSlash + `\`)
	if err != nil {
		if errors.Is(err, errorFVELockedVolume) {
			return true, err
		}
		return false, nil
	}
	_ = windows.CloseHandle(h)
	return false, nil
}

func displayVolumeName(v winVolumeInfo) string {
	if len(v.MountPoints) > 0 {
		return v.MountPoints[0]
	}
	return v.VolumeGUID
}

func findMatchingVolume(vols []winVolumeInfo, diskIdx int, offset, size int64) (winVolumeInfo, bool) {
	for _, v := range vols {
		if v.DiskNumber == diskIdx && v.StartOffset == offset {
			// Acepta una ligera tolerancia al final si el FS es unos sectores menor que la partición.
			diff := size - v.ExtentLen
			if diff < 0 {
				diff = -diff
			}
			if diff <= 16<<20 {
				return v, true
			}
		}
	}
	return winVolumeInfo{}, false
}

// enumerateWindowsSingleExtentVolumes enumera todos los volúmenes locales y se
// queda con los que residen en un único extent físico del disco diskIdx.
func enumerateWindowsSingleExtentVolumes(diskIdx int) []winVolumeInfo {
	var out []winVolumeInfo
	var nameBuf [windows.MAX_PATH + 1]uint16
	findH, err := windows.FindFirstVolume(&nameBuf[0], uint32(len(nameBuf)))
	if err != nil {
		return nil
	}
	defer windows.FindVolumeClose(findH)

	for {
		volGUID := windows.UTF16ToString(nameBuf[:])
		if info, ok := inspectWindowsVolume(volGUID, diskIdx); ok {
			out = append(out, info)
		}
		if err := windows.FindNextVolume(findH, &nameBuf[0], uint32(len(nameBuf))); err != nil {
			break
		}
	}
	return out
}

func inspectWindowsVolume(volGUID string, wantDisk int) (winVolumeInfo, bool) {
	devNoSlash := strings.TrimRight(volGUID, `\`)
	p, err := windows.UTF16PtrFromString(devNoSlash)
	if err != nil {
		return winVolumeInfo{}, false
	}
	h, err := windows.CreateFile(
		p,
		0, // 0 basta para consultar extents sin exigir montaje ni permisos sobre el FS
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return winVolumeInfo{}, false
	}
	var extBuf [64]byte
	var ret uint32
	derr := windows.DeviceIoControl(
		h,
		ioctlVolumeGetVolumeDiskExtents,
		nil, 0,
		&extBuf[0], uint32(len(extBuf)),
		&ret, nil,
	)
	_ = windows.CloseHandle(h)
	if derr != nil || ret < 32 {
		return winVolumeInfo{}, false
	}
	numExtents := binary.LittleEndian.Uint32(extBuf[0:4])
	if numExtents != 1 {
		// Volúmenes dinámicos / Storage Spaces multi-disco: fuera del mapeo 1:1 de partición.
		return winVolumeInfo{}, false
	}
	diskNum := int(binary.LittleEndian.Uint32(extBuf[8:12]))
	if diskNum != wantDisk {
		return winVolumeInfo{}, false
	}
	startOff := int64(binary.LittleEndian.Uint64(extBuf[16:24]))
	extLen := int64(binary.LittleEndian.Uint64(extBuf[24:32]))

	info := winVolumeInfo{
		VolumeGUID:  volGUID,
		DevicePath:  devNoSlash,
		DiskNumber:  diskNum,
		StartOffset: startOff,
		ExtentLen:   extLen,
		MountPoints: queryVolumeMountPoints(volGUID),
	}
	info.Label, info.Filesystem = queryVolumeFSInfo(volGUID)
	return info, true
}

func queryVolumeMountPoints(volGUID string) []string {
	vp, err := windows.UTF16PtrFromString(volGUID)
	if err != nil {
		return nil
	}
	buf := make([]uint16, 1024)
	var retLen uint32
	err = windows.GetVolumePathNamesForVolumeName(vp, &buf[0], uint32(len(buf)), &retLen)
	if errors.Is(err, windows.ERROR_MORE_DATA) && retLen > uint32(len(buf)) {
		buf = make([]uint16, retLen)
		err = windows.GetVolumePathNamesForVolumeName(vp, &buf[0], uint32(len(buf)), &retLen)
	}
	if err != nil {
		return nil
	}
	var mounts []string
	start := 0
	for i := 0; i < int(retLen) && i < len(buf); i++ {
		if buf[i] == 0 {
			if i > start {
				mounts = append(mounts, windows.UTF16ToString(buf[start:i]))
			}
			start = i + 1
		}
	}
	return mounts
}

func queryVolumeFSInfo(volGUID string) (label, fsName string) {
	vp, err := windows.UTF16PtrFromString(volGUID)
	if err != nil {
		return "", ""
	}
	var labelBuf [windows.MAX_PATH + 1]uint16
	var fsBuf [windows.MAX_PATH + 1]uint16
	var serial, maxComp, flags uint32
	if err := windows.GetVolumeInformation(
		vp,
		&labelBuf[0], uint32(len(labelBuf)),
		&serial, &maxComp, &flags,
		&fsBuf[0], uint32(len(fsBuf)),
	); err != nil {
		return "", ""
	}
	return windows.UTF16ToString(labelBuf[:]), windows.UTF16ToString(fsBuf[:])
}

// --- Creación y destrucción de instantáneas VSS vía CIM (decisión G01) ---

const psCreateShadowScript = `$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$vol = $env:BDR_VSS_VOLUME
$r = Invoke-CimMethod -ClassName Win32_ShadowCopy -MethodName Create -Arguments @{ Volume = $vol; Context = 'ClientAccessible' }
if ($r.ReturnValue -ne 0) {
  throw "Win32_ShadowCopy.Create returned code $($r.ReturnValue)"
}
$id = [string]$r.ShadowID
$sc = Get-CimInstance -ClassName Win32_ShadowCopy | Where-Object { $_.ID -eq $id } | Select-Object -First 1
if (-not $sc -or -not $sc.DeviceObject) {
  throw "Snapshot $id did not return DeviceObject"
}
[pscustomobject]@{ id = [string]$sc.ID; device_object = [string]$sc.DeviceObject; volume = $vol } | ConvertTo-Json -Compress`

const psDeleteShadowScript = `$ErrorActionPreference = 'SilentlyContinue'
$id = $env:BDR_VSS_SHADOW_ID
if ($id) {
  $sc = Get-CimInstance -ClassName Win32_ShadowCopy | Where-Object { $_.ID -eq $id }
  if ($sc) { Remove-CimInstance -InputObject $sc }
}`

func createVSSShadowCopy(ctx context.Context, volGUID string) (vssShadowRecord, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psCreateShadowScript)
	cmd.Env = append(os.Environ(), "BDR_VSS_VOLUME="+volGUID)
	cmd.SysProcAttr = probeSysProcAttr()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return vssShadowRecord{}, fmt.Errorf("%s", msg)
	}
	var rec vssShadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &rec); err != nil {
		return vssShadowRecord{}, fmt.Errorf("invalid VSS response: %w (%s)", err, stdout.String())
	}
	rec.DeviceObject = strings.TrimRight(strings.TrimSpace(rec.DeviceObject), `\`)
	if rec.ID == "" || rec.DeviceObject == "" {
		return vssShadowRecord{}, fmt.Errorf("incomplete VSS snapshot: %+v", rec)
	}
	return rec, nil
}

func deleteVSSShadowCopy(shadowID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psDeleteShadowScript)
	cmd.Env = append(os.Environ(), "BDR_VSS_SHADOW_ID="+shadowID)
	cmd.SysProcAttr = probeSysProcAttr()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s (%v)", strings.TrimSpace(stderr.String()), err)
	}
	return nil
}

// --- Mapa de clústeres NTFS y extents de archivos excluidos ---

func buildNTFSShadowMask(
	ctx context.Context,
	shadowHandle windows.Handle,
	shadowDevice string,
	partSize int64,
	mountPoints []string,
	excludes []string,
	part *pkgimg.Partition,
	matchedExcludes map[string]bool,
	log *logging.Logger,
	progress func(string),
) (*clusterMask, error) {
	bytesPerCluster, totalClusters, err := queryNTFSVolumeGeometry(shadowHandle)
	if err != nil {
		// Sin geometría fiable NO se pueden aplicar exclusiones basadas en
		// LCN: con un tamaño de clúster supuesto distinto del real, el
		// put a cero caería en archivos arbitrarios del volumen (o en la
		// MFT). Se captura todo (máscara todo-asignado) y se propaga el
		// error al llamante para que decida.
		mask := newAllAllocatedMask(partSize, 4096)
		progress("warning: NTFS volume geometry unavailable; capturing the volume complete, without folder exclusions")
		return mask, err
	}

	bitmap, berr := queryNTFSVolumeBitmap(shadowHandle, totalClusters)
	var mask *clusterMask
	if berr != nil {
		mask = newAllAllocatedMask(partSize, bytesPerCluster)
	} else {
		mask = newClusterMaskFromBitmap(bitmap, totalClusters, bytesPerCluster)
	}

	applyAllExclusionsToShadow(ctx, shadowDevice, mountPoints, excludes, part, matchedExcludes, mask, log, progress)
	return mask, berr
}

func applyAllExclusionsToShadow(
	ctx context.Context,
	shadowDevice string,
	mountPoints []string,
	excludes []string,
	part *pkgimg.Partition,
	matchedExcludes map[string]bool,
	mask *clusterMask,
	log *logging.Logger,
	progress func(string),
) {
	shadowRoot := strings.TrimRight(shadowDevice, `\`) + `\`

	// 1. Archivos transitorios del sistema en la raíz del volumen (hibernación y paginación).
	for _, sysFile := range []string{"pagefile.sys", "hiberfil.sys", "swapfile.sys"} {
		_ = excludeFileDataStreams(shadowRoot+sysFile, mask, false)
	}

	// 2. Carpetas excluidas por el plan que caen dentro de este volumen.
	for _, ex := range excludes {
		relSlash, ok := matchVolumeExclude(ex, mountPoints, true)
		if !ok {
			continue
		}
		if matchedExcludes != nil {
			matchedExcludes[strings.ToLower(strings.TrimSpace(ex))] = true
		}
		part.ExcludedPaths = appendUniqueString(part.ExcludedPaths, relSlash)
		relWin := strings.TrimPrefix(strings.ReplaceAll(relSlash, "/", `\`), `\`)
		targetShadowPath := shadowRoot + relWin

		if progress != nil {
			progress(fmt.Sprintf("calculando bloques excluidos de %s", ex))
		}
		beforeBytes := mask.excludedBytes
		filesExcluded, extErrs, lastExtErr, werr := walkAndExcludeShadowTree(ctx, targetShadowPath, mask)
		deltaBytes := mask.excludedBytes - beforeBytes
		if werr != nil {
			if progress != nil {
				progress(fmt.Sprintf("warning: excluded path %s not found or inaccessible in the shadow (%v)", ex, werr))
			}
			if log != nil {
				log.Info("excluded path not present or inaccessible on the volume (ignored)",
					"exclude", ex, "detail", werr.Error())
			}
		} else {
			msg := fmt.Sprintf("exclusion %s: %d files processed, %s skipped from upload",
				ex, filesExcluded, humanBytes(deltaBytes))
			if extErrs > 0 && lastExtErr != nil {
				msg += fmt.Sprintf(" (%d errores de extents: %v)", extErrs, lastExtErr)
			}
			if progress != nil {
				progress(msg)
			}
			if log != nil {
				log.Info("carpeta excluida procesada en sombra VSS",
					"exclude", ex, "files", filesExcluded, "excluded_bytes", deltaBytes, "extent_errors", extErrs)
			}
		}
	}
}

func queryNTFSVolumeGeometry(h windows.Handle) (bytesPerCluster, totalClusters int64, err error) {
	var buf [128]byte
	var ret uint32
	if err := windows.DeviceIoControl(
		h,
		fsctlGetNtfsVolumeData,
		nil, 0,
		&buf[0], uint32(len(buf)),
		&ret, nil,
	); err != nil {
		return 0, 0, err
	}
	if ret < 48 {
		return 0, 0, fmt.Errorf("NTFS_VOLUME_DATA corto (%d bytes)", ret)
	}
	totalClusters = int64(binary.LittleEndian.Uint64(buf[16:24]))
	bytesPerCluster = int64(binary.LittleEndian.Uint32(buf[44:48]))
	if bytesPerCluster <= 0 || totalClusters <= 0 {
		return 0, 0, fmt.Errorf("invalid NTFS geometry (cluster=%d total=%d)", bytesPerCluster, totalClusters)
	}
	return bytesPerCluster, totalClusters, nil
}

func queryNTFSVolumeBitmap(h windows.Handle, totalClusters int64) ([]byte, error) {
	totalBytes := int((totalClusters + 7) / 8)
	result := make([]byte, totalBytes)
	// Consulta en ventanas de hasta 16 MiB de bitmap (= 512 GiB con clúster de 4 KiB).
	const maxChunkBitmapBytes = 16 << 20
	chunkBuf := make([]byte, 16+minInt(totalBytes+64, maxChunkBitmapBytes))

	var startLCN int64
	for startLCN < totalClusters {
		var inBuf [8]byte
		binary.LittleEndian.PutUint64(inBuf[:], uint64(startLCN))
		var ret uint32
		err := windows.DeviceIoControl(
			h,
			fsctlGetVolumeBitmap,
			&inBuf[0], uint32(len(inBuf)),
			&chunkBuf[0], uint32(len(chunkBuf)),
			&ret, nil,
		)
		more := errors.Is(err, windows.ERROR_MORE_DATA)
		if err != nil && !more {
			return nil, err
		}
		if ret <= 16 {
			break
		}
		actualStart := int64(binary.LittleEndian.Uint64(chunkBuf[0:8]))
		payload := chunkBuf[16:ret]
		dstByteIdx := int(actualStart / 8)
		if dstByteIdx < len(result) {
			n := copy(result[dstByteIdx:], payload)
			startLCN = actualStart + int64(n)*8
		} else {
			break
		}
		if !more {
			break
		}
	}
	return result, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// walkAndExcludeShadowTree recorre recursivamente una ruta dentro de una
// instantánea VSS usando FindFirstFileW sin seguir reparse points (junctions o
// symlinks) y marca como excluidos todos los extents de archivos regulares.
func walkAndExcludeShadowTree(ctx context.Context, rootShadowPath string, mask *clusterMask) (filesCount, extErrs int64, lastExtErr, walkErr error) {
	rootPtr, err := windows.UTF16PtrFromString(rootShadowPath)
	if err != nil {
		return 0, 0, nil, err
	}
	var rootData windows.Win32finddata
	h0, err := windows.FindFirstFile(rootPtr, &rootData)
	if err != nil {
		return 0, 0, nil, err
	}
	_ = windows.FindClose(h0)

	// Si el usuario indicó directamente un archivo o un reparse point, no
	// descendemos como directorio.
	if (rootData.FileAttributes & windows.FILE_ATTRIBUTE_DIRECTORY) == 0 {
		if (rootData.FileAttributes & windows.FILE_ATTRIBUTE_REPARSE_POINT) == 0 {
			if e := excludeFileDataStreams(rootShadowPath, mask, true); e != nil {
				return 1, 1, e, nil
			}
			return 1, 0, nil, nil
		}
		return 0, 0, nil, nil
	}
	if (rootData.FileAttributes & windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return 0, 0, nil, nil
	}

	stack := []string{strings.TrimRight(rootShadowPath, `\`)}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return filesCount, extErrs, lastExtErr, ctx.Err()
		}
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		pattern, perr := windows.UTF16PtrFromString(dir + `\*`)
		if perr != nil {
			continue
		}
		var fd windows.Win32finddata
		fh, ferr := windows.FindFirstFile(pattern, &fd)
		if ferr != nil {
			continue
		}
		for {
			name := windows.UTF16ToString(fd.FileName[:])
			if name != "." && name != ".." && name != "" {
				full := dir + `\` + name
				isReparse := (fd.FileAttributes & windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0
				isDir := (fd.FileAttributes & windows.FILE_ATTRIBUTE_DIRECTORY) != 0
				if isDir {
					// Nunca seguir junctions/symlinks hacia fuera de la carpeta excluida.
					if !isReparse {
						stack = append(stack, full)
					}
				} else if !isReparse {
					if e := excludeFileDataStreams(full, mask, true); e != nil {
						extErrs++
						lastExtErr = e
					}
					filesCount++
				}
			}
			if nerr := windows.FindNextFile(fh, &fd); nerr != nil {
				break
			}
		}
		_ = windows.FindClose(fh)
	}
	return filesCount, extErrs, lastExtErr, nil
}

// excludeFileDataStreams excluye el stream principal $DATA del archivo y
// cualquier Alternate Data Stream (:$DATA) no residente.
func excludeFileDataStreams(shadowFilePath string, mask *clusterMask, countUserExcluded bool) error {
	err := excludeSingleStreamExtents(shadowFilePath, mask, countUserExcluded)
	for _, ads := range listAlternateDataStreams(shadowFilePath) {
		_ = excludeSingleStreamExtents(shadowFilePath+ads, mask, countUserExcluded)
	}
	return err
}

func listAlternateDataStreams(shadowFilePath string) []string {
	if err := procFindFirstStreamW.Find(); err != nil {
		return nil
	}
	p, err := windows.UTF16PtrFromString(shadowFilePath)
	if err != nil {
		return nil
	}
	var sd winFindStreamData
	r1, _, _ := procFindFirstStreamW.Call(
		uintptr(unsafe.Pointer(p)),
		0, // FindStreamInfoStandard
		uintptr(unsafe.Pointer(&sd)),
		0,
	)
	sh := windows.Handle(r1)
	if sh == windows.InvalidHandle || sh == 0 {
		return nil
	}
	defer windows.FindClose(sh)

	var streams []string
	for {
		name := windows.UTF16ToString(sd.StreamName[:])
		if sd.StreamSize > 0 &&
			!strings.EqualFold(name, "::$DATA") &&
			strings.HasSuffix(strings.ToUpper(name), ":$DATA") {
			streams = append(streams, name)
		}
		r2, _, _ := procFindNextStreamW.Call(uintptr(sh), uintptr(unsafe.Pointer(&sd)))
		if r2 == 0 {
			break
		}
	}
	return streams
}

func excludeSingleStreamExtents(streamPath string, mask *clusterMask, countUserExcluded bool) error {
	p, err := windows.UTF16PtrFromString(streamPath)
	if err != nil {
		return err
	}
	err = queryExtentsWithAccess(p, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, mask, countUserExcluded)
	if err != nil {
		// Algunos controladores o filtros en dispositivos GLOBALROOT exigen lectura de datos.
		if err2 := queryExtentsWithAccess(p, windows.GENERIC_READ, mask, countUserExcluded); err2 == nil {
			return nil
		}
	}
	return err
}

func queryExtentsWithAccess(p *uint16, desiredAccess uint32, mask *clusterMask, countUserExcluded bool) error {
	h, err := windows.CreateFile(
		p,
		desiredAccess,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	outBuf := make([]byte, 64<<10) // caben ~4095 fragmentos por iteración
	var startVCN int64
	for {
		var inBuf [8]byte
		binary.LittleEndian.PutUint64(inBuf[:], uint64(startVCN))
		var ret uint32
		err := windows.DeviceIoControl(
			h,
			fsctlGetRetrievalPointers,
			&inBuf[0], uint32(len(inBuf)),
			&outBuf[0], uint32(len(outBuf)),
			&ret, nil,
		)
		if errors.Is(err, windows.ERROR_HANDLE_EOF) {
			return nil // archivo vacío o residente en $MFT
		}
		more := errors.Is(err, windows.ERROR_MORE_DATA)
		if err != nil && !more {
			return err
		}
		if ret < 32 {
			return nil
		}
		extentCount := int(binary.LittleEndian.Uint32(outBuf[0:4]))
		prevVCN := int64(binary.LittleEndian.Uint64(outBuf[8:16]))
		maxExtents := (int(ret) - 16) / 16
		if extentCount > maxExtents {
			extentCount = maxExtents
		}
		for i := 0; i < extentCount; i++ {
			off := 16 + i*16
			nextVCN := int64(binary.LittleEndian.Uint64(outBuf[off : off+8]))
			lcn := int64(binary.LittleEndian.Uint64(outBuf[off+8 : off+16]))
			clusters := nextVCN - prevVCN
			if lcn >= 0 && clusters > 0 {
				mask.excludeExtent(lcn, clusters, countUserExcluded)
			}
			prevVCN = nextVCN
		}
		if !more || extentCount == 0 {
			break
		}
		startVCN = prevVCN
	}
	return nil
}

// enableBackupPrivilege activa SeBackupPrivilege en el token del proceso (p. ej.
// servicio LocalSystem) para poder enumerar carpetas cuyas DACL bloqueen la
// lectura ordinaria.
func enableBackupPrivilege() {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return
	}
	defer token.Close()

	privName, err := syscall.UTF16PtrFromString("SeBackupPrivilege")
	if err != nil {
		return
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, privName, &luid); err != nil {
		return
	}
	tp := windows.Tokenprivileges{
		PrivilegeCount: 1,
		Privileges: [1]windows.LUIDAndAttributes{
			{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED},
		},
	}
	_ = windows.AdjustTokenPrivileges(token, false, &tp, 0, nil, nil)
}
