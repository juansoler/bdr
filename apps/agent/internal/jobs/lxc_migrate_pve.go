// Migración directa Proxmox → Proxmox de contenedores LXC (MIGRATE_LXC_SEND /
// MIGRATE_LXC_RECV) sin pasar por el storage de backup:
//   - MIGRATE_LXC_SEND: pct config → vzdump <vmid> --stdout → zstd en vuelo →
//     writeFramedStream al MigrateRelay de bdr-control.
//   - MIGRATE_LXC_RECV: readFramedStream desde el relay a archivo temporal
//     verificando SHA-256 → pct restore con remapeo de storage/bridge y política
//     de VMID → verificación opcional bit a bit del rootfs → pct start si
//     StartAfter == true.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"

	"github.com/klauspost/compress/zstd"
)

type lxcMigrateHeader struct {
	VMID   int               `json:"vmid"`
	Name   string            `json:"name"`
	Node   string            `json:"node,omitempty"`
	Mode   string            `json:"mode"`
	Config map[string]string `json:"config"`
}

// MigrateLXCSend ejecuta el extremo emisor de una migración directa LXC PVE → PVE.
func (r *VMRunner) MigrateLXCSend(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigrateLXCSendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}

	cfgOut, err := runProbe(60, "pct", "config", strconv.Itoa(payload.VMID))
	if err != nil {
		return nil, &CodeError{Code: "E_LXC_CONFIG", Message: err.Error()}
	}
	cfg := parseQMConfig(cfgOut)
	name := payload.Name
	if name == "" {
		name = cfg["hostname"]
	}
	if name == "" {
		name = fmt.Sprintf("ct%d", payload.VMID)
	}

	modes := []string{"stop"}
	if strings.EqualFold(strings.TrimSpace(payload.ConsistencyMode), "snapshot") {
		modes = []string{"snapshot", "stop"}
	}

	start := time.Now()
	var (
		usedMode  string
		bytesWire int64
		shaHex    string
		lastErr   error
	)

	for _, m := range modes {
		cmd, stdout, stderr, serr := startVzdump(ctx, payload.VMID, m)
		if serr != nil {
			lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: serr.Error()}
			continue
		}
		hdrBytes, _ := json.Marshal(lxcMigrateHeader{
			VMID: payload.VMID, Name: name, Node: payload.Node, Mode: m, Config: cfg,
		})

		pr, pw := io.Pipe()
		pushErrCh := make(chan error, 1)
		go func() {
			perr := stream.PushMigrateStream(ctx, payload.SessionID, pr)
			if perr != nil {
				_ = pr.CloseWithError(perr)
			} else {
				_ = pr.Close()
			}
			pushErrCh <- perr
		}()

		// Compresión zstd en vuelo sobre stdout de vzdump.
		zpr, zpw := io.Pipe()
		go func() {
			zw, zerr := zstd.NewWriter(zpw, zstd.WithEncoderConcurrency(1))
			if zerr != nil {
				_ = zpw.CloseWithError(zerr)
				return
			}
			if _, cerr := io.Copy(zw, stdout); cerr != nil {
				_ = zw.Close()
				_ = zpw.CloseWithError(cerr)
				return
			}
			if cerr := zw.Close(); cerr != nil {
				_ = zpw.CloseWithError(cerr)
				return
			}
			_ = zpw.Close()
		}()

		progress(10, fmt.Sprintf("streaming LXC %d (%s, mode=%s)", payload.VMID, name, m), 0)
		var lastNotify time.Time
		sha, werr := writeFramedStream(ctx, pw, hdrBytes, zpr, func(total int64) {
			bytesWire = total
			if lastNotify.IsZero() || time.Since(lastNotify) >= 2*time.Second {
				lastNotify = time.Now()
				progress(50, fmt.Sprintf("streaming LXC %d: %s", payload.VMID, humanBytes(total)), total)
			}
		})
		_ = zpr.Close()
		if werr != nil {
			_ = pw.CloseWithError(werr)
			<-pushErrCh
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, &CodeError{Code: "E_STREAM", Message: werr.Error()}
		}
		_ = pw.Close()

		waitErr := cmd.Wait()
		if pushErr := <-pushErrCh; pushErr != nil {
			return nil, &CodeError{Code: "E_STREAM", Message: "relay push failed: " + pushErr.Error()}
		}
		if waitErr == nil {
			usedMode = m
			shaHex = sha
			break
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: "vzdump: " + firstLines(msg, 2)}
		if bytesWire > 0 || m == "stop" {
			break
		}
	}

	if usedMode == "" {
		if lastErr == nil {
			lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: "vzdump failed"}
		}
		return nil, lastErr
	}

	progress(100, fmt.Sprintf("LXC %d stream completed", payload.VMID), bytesWire)
	return json.Marshal(contracts.MigrateLXCSendJobResult{
		SessionID:     payload.SessionID,
		Mode:          usedMode,
		ArchiveSHA256: shaHex,
		BytesSentRaw:  lxcEstimatedBytes(cfg),
		BytesSentWire: bytesWire,
		DurationSec:   time.Since(start).Seconds(),
	})
}

type lxcRecvProvisioner interface {
	RestoreLXCFromArchive(ctx context.Context, hdr lxcMigrateHeader, payload contracts.MigrateLXCRecvJobPayload, archivePath string, progress func(percent int, msg string, bytesDone int64)) (targetVMID int, targetName string, storage string, verified bool, err error)
}

type realLXCRecvProvisioner struct {
	r *VMRunner
}

func (p realLXCRecvProvisioner) RestoreLXCFromArchive(ctx context.Context, hdr lxcMigrateHeader, payload contracts.MigrateLXCRecvJobPayload, archivePath string, progress func(percent int, msg string, bytesDone int64)) (int, string, string, bool, error) {
	reqVMID := payload.TargetVMID
	if reqVMID <= 0 {
		reqVMID = hdr.VMID
	}
	targetVMID, err := resolveTargetVMID(reqVMID, payload.VMIDPolicy)
	if err != nil {
		code := "E_LXC_RESTORE"
		if strings.Contains(err.Error(), "already exists") {
			code = "E_VMID_CONFLICT"
		}
		return 0, "", "", false, &CodeError{Code: code, Message: err.Error()}
	}

	origStorage := lxcRootfsStorage(hdr.Config)
	storage := remapStorageForDisk(origStorage+":0", payload.StorageMap, payload.TargetStorage)
	if storage == "" {
		storage = origStorage
	}
	targetName := strings.TrimSpace(payload.TargetName)
	if targetName == "" {
		targetName = hdr.Name
	}

	progress(70, fmt.Sprintf("pct restore %d (storage %s)", targetVMID, storage), 0)
	args := []string{"restore", strconv.Itoa(targetVMID), archivePath, "--storage", storage}
	if targetName != "" {
		args = append(args, "--hostname", targetName)
	}
	if _, rerr := runProbe(1800, "pct", args...); rerr != nil {
		return 0, "", "", false, &CodeError{Code: "E_LXC_RESTORE", Message: "pct restore: " + rerr.Error()}
	}

	applyLXCNetRemap(targetVMID, hdr.Config, payload.BridgeMap, payload.NetLinkDown)

	verify := payload.Verify == nil || *payload.Verify
	if verify {
		progress(88, "verifying LXC rootfs bit-for-bit", 0)
		if verr := p.r.verifyLXCRootfs(ctx, targetVMID, archivePath, targetName != "" && targetName != hdr.Name); verr != nil {
			return 0, "", "", false, &CodeError{Code: "E_RESTORE_VERIFY", Message: "LXC verification failed: " + verr.Error()}
		}
	}

	if payload.StartAfter {
		progress(95, fmt.Sprintf("pct start %d", targetVMID), 0)
		if _, serr := runProbe(300, "pct", "start", strconv.Itoa(targetVMID)); serr != nil {
			if p.r.Log != nil {
				p.r.Log.Warn("pct start failed after LXC migration", "vmid", targetVMID, "error", serr.Error())
			}
		}
	}

	return targetVMID, targetName, storage, verify, nil
}

// MigrateLXCRecv ejecuta el extremo receptor de una migración directa LXC PVE → PVE.
func (r *VMRunner) MigrateLXCRecv(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigrateLXCRecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	return r.migrateLXCRecvWithProvisioner(ctx, stream, payload, realLXCRecvProvisioner{r: r}, progress)
}

func (r *VMRunner) migrateLXCRecvWithProvisioner(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigrateLXCRecvJobPayload, prov lxcRecvProvisioner,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	if strings.TrimSpace(payload.TargetStorage) == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_storage is required"}
	}

	start := time.Now()
	progress(5, "waiting for source LXC stream", 0)
	rc, err := stream.PullMigrateStream(ctx, payload.SessionID)
	if err != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "relay pull failed: " + err.Error()}
	}
	defer rc.Close()

	tmpDir := os.TempDir()
	if r.DataDir != "" {
		tmpDir = filepath.Join(r.DataDir, "tmp")
		_ = os.MkdirAll(tmpDir, 0o700)
	}
	tmpFile, err := os.CreateTemp(tmpDir, "bdr-lxc-mig-*.tar.zst")
	if err != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "create temp archive: " + err.Error()}
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	var lastNotify time.Time
	hdrBytes, _, rerr := readFramedStream(ctx, rc, tmpFile, func(total int64) {
		if lastNotify.IsZero() || time.Since(lastNotify) >= 2*time.Second {
			lastNotify = time.Now()
			progress(40, fmt.Sprintf("receiving LXC archive: %s", humanBytes(total)), total)
		}
	})
	if rerr != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: rerr.Error()}
	}
	if err := tmpFile.Close(); err != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: err.Error()}
	}

	var hdr lxcMigrateHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "invalid LXC stream header: " + err.Error()}
	}

	targetVMID, targetName, storage, verified, perr := prov.RestoreLXCFromArchive(ctx, hdr, payload, tmpPath, progress)
	if perr != nil {
		return nil, perr
	}
	progress(100, fmt.Sprintf("LXC %d migrated", targetVMID), 0)
	return json.Marshal(contracts.MigrateLXCRecvJobResult{
		SessionID:     payload.SessionID,
		TargetVMID:    targetVMID,
		TargetName:    targetName,
		TargetStorage: storage,
		Verified:      verified,
		DurationSec:   time.Since(start).Seconds(),
	})
}
