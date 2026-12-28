// Backup, restauración y migración directa de la configuración de un nodo
// Proxmox VE (BACKUP_PVE_HOST / RESTORE_PVE_HOST / MIGRATE_PVE_HOST_SEND /
// MIGRATE_PVE_HOST_RECV).
//
// Diseño seguro por capas:
//   - Backup: captura completa de /etc/pve (usuarios, ACLs, firewall,
//     datacenter, storages, SDN, jobs, configs de nodo y guests), ficheros
//     de red/sistema (/etc/network/interfaces, hosts, fstab, modprobe.d,
//     crontabs) y copia consistente de /var/lib/pve-cluster/config.db vía
//     sqlite3 .backup.
//   - Restore/Migración en destino: crea primero un tarball de rollback en
//     /var/backups/, aplica solo las capas portables seleccionadas (nunca
//     sobrescribe /etc/network/interfaces ni corosync.conf activos), hace
//     merge seguro de storages remotos (nfs/cifs/pbs/iscsi) sin tocar los
//     storages locales del destino, y deposita los ficheros de sistema en
//     /var/backups/bdr-pve-restore/<op-id>/ para revisión manual.
package jobs

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/version"

	"github.com/klauspost/compress/zstd"
)

type pveHostEnv struct {
	pveDir       string
	etcDir       string
	crontabsDir  string
	clusterDB    string
	backupDir    string
	probe        func(timeoutSec int, name string, args ...string) (string, error)
	hostnameFunc func() (string, error)
}

func defaultPVEHostEnv() pveHostEnv {
	return pveHostEnv{
		pveDir:       "/etc/pve",
		etcDir:       "/etc",
		crontabsDir:  "/var/spool/cron/crontabs",
		clusterDB:    "/var/lib/pve-cluster/config.db",
		backupDir:    "/var/backups",
		probe:        runProbe,
		hostnameFunc: os.Hostname,
	}
}

type pveHostInfo struct {
	Node        string                        `json:"node"`
	PVEVersion  string                        `json:"pve_version,omitempty"`
	ClusterName string                        `json:"cluster_name,omitempty"`
	Bridges     []string                      `json:"bridges,omitempty"`
	Storages    []contracts.PVEStorageSummary `json:"storages,omitempty"`
	CapturedAt  string                        `json:"captured_at"`
}

var remotePVEStorageTypes = map[string]bool{
	"nfs":         true,
	"cifs":        true,
	"pbs":         true,
	"iscsi":       true,
	"iscsidirect": true,
	"glusterfs":   true,
	"cephfs":      true,
	"rbd":         true,
}

var localPVEStorageTypes = map[string]bool{
	"dir":     true,
	"lvm":     true,
	"lvmthin": true,
	"zfspool": true,
	"btrfs":   true,
}

// BackupPVEHost captura la configuración del nodo Proxmox VE y la sube por
// segmentos al destino de almacenamiento con manifiesto Kind "pve_host".
func (r *VMRunner) BackupPVEHost(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.BackupPVEHostJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	return r.backupPVEHostWithEnv(ctx, creds, payload, defaultPVEHostEnv(), progress)
}

func (r *VMRunner) backupPVEHostWithEnv(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.BackupPVEHostJobPayload, env pveHostEnv,
	progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	start := time.Now()
	progress(5, "collecting Proxmox host configuration", 0)

	var (
		archiveBytes []byte
		info         pveHostInfo
		filesCount   int
		warnings     []string
		engineName   = "bdr-legacy"
		proxType     = "pve"
	)
	if runtime.GOOS == "linux" && env.pveDir == "/etc/pve" {
		var pt string
		archiveBytes, info, filesCount, pt, warnings, err = collectWithProxSave(ctx, env, payload)
		if err != nil {
			return nil, &CodeError{Code: "E_PVE_HOST_BACKUP", Message: err.Error()}
		}
		engineName = "proxsave"
		if pt != "" {
			proxType = pt
		}
	} else {
		archiveBytes, info, filesCount, warnings, err = buildPVEHostArchive(env, payload.Node, payload.IncludeSecrets)
		if err != nil {
			return nil, &CodeError{Code: "E_PVE_HOST_BACKUP", Message: err.Error()}
		}
	}
	for _, w := range warnings {
		if r.Log != nil {
			r.Log.Warn(w)
		}
	}

	encrypted := false
	if strings.TrimSpace(payload.AgePublicKey) != "" {
		enc, eerr := encryptWithAge(archiveBytes, payload.AgePublicKey)
		if eerr != nil {
			return nil, &CodeError{Code: "E_PVE_HOST_ENCRYPT", Message: eerr.Error()}
		}
		archiveBytes = enc
		encrypted = true
	}

	machine := guestMachine(info.Node, "pve-host")
	date := time.Now().UTC().Format(dateFormat)
	dest, err := newUploadDestWithResume(ctx, creds, "pve-host", machine, date, payload.ResumePrefix, payload.RetentionDays)
	if err != nil {
		return nil, err
	}
	defer func() { attachCleanupPrefix(err, dest) }()

	archSum := sha256Hex(archiveBytes)
	manifest := &pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    fmt.Sprintf("pve-host-%s-%d", sanitizeMachine(info.Node), start.UnixMilli()),
		RunID:         payload.InstanceID,
		AgentID:       r.AgentID,
		Host:          pkgimg.Host{Hostname: info.Node, OSFamily: "linux", OSVersion: info.PVEVersion, Arch: runtime.GOARCH},
		Kind:          "pve_host",
		Consistency:   "filesystem_consistent",
		CapturedAt:    start.UTC().Format(time.RFC3339),
		Tooling:       pkgimg.Tooling{AgentVersion: version.Version},
		PVEHost: &pkgimg.PVEHostMeta{
			Node:          info.Node,
			PVEVersion:    info.PVEVersion,
			ClusterName:   info.ClusterName,
			ArchiveSHA256: archSum,
			Bridges:       info.Bridges,
			FilesCount:    filesCount,
			Engine:        engineName,
			ProxmoxType:   proxType,
			Encrypted:     encrypted,
		},
		Disks: []pkgimg.Disk{{Index: 0, TotalBytes: int64(len(archiveBytes))}},
	}

	total := int64(len(archiveBytes))
	var offset int64
	seg := 0
	for offset < total {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job canceled"}
		}
		end := offset + int64(imageSegmentSize)
		if end > total {
			end = total
		}
		chunk := archiveBytes[offset:end]
		sum := sha256Hex(chunk)
		name := fmt.Sprintf("pve-host-seg%04d", seg)
		key, _, uerr := dest.putSegment(ctx, dest.Prefix()+name+"-"+sum, chunk, time.Now().UTC())
		if uerr != nil {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "upload host config segment: " + uerr.Error()}
		}
		manifest.Streams = append(manifest.Streams, pkgimg.Stream{
			Disk: 0, Segment: seg, Name: name,
			Offset: offset, Bytes: int64(len(chunk)), SHA256: sum,
			State: pkgimg.SegmentCompleted, Blob: key,
		})
		seg++
		offset = end
		pct := 10 + int((offset*80)/maxInt64(total, 1))
		progress(pct, fmt.Sprintf("uploading host config segment %d (%s / %s)", seg, humanBytes(offset), humanBytes(total)), offset)
	}

	out, err := finishCapture(ctx, dest, manifest, "pve-host", progress, total)
	if err != nil {
		return nil, err
	}
	localCopyWritten := ""
	if strings.TrimSpace(payload.LocalCopyPath) != "" {
		lpath, lerr := writeLocalPVEHostCopy(payload.LocalCopyPath, info.Node, manifest.ManifestID, encrypted, archiveBytes)
		if lerr != nil {
			if r.Log != nil {
				r.Log.Warn("local copy failed: " + lerr.Error())
			}
		} else {
			localCopyWritten = lpath
		}
	}
	progress(100, fmt.Sprintf("Proxmox host configuration backed up (%d files)", filesCount), total)
	return json.Marshal(contracts.PVEHostBackupResult{
		ManifestID:     manifest.ManifestID,
		ManifestKey:    out.manifestKey,
		ManifestSHA256: manifest.Tooling.ManifestSHA256,
		ArchiveSHA256:  archSum,
		Node:           info.Node,
		Engine:         engineName,
		ProxmoxType:    proxType,
		Encrypted:      encrypted,
		LocalCopyPath:  localCopyWritten,
		PVEVersion:     info.PVEVersion,
		ClusterName:    info.ClusterName,
		Bridges:        info.Bridges,
		Storages:       info.Storages,
		FilesCount:     filesCount,
		BytesTotal:     total,
		DurationMS:     time.Since(start).Milliseconds(),
	})
}

// RestorePVEHost descarga la configuración de nodo PVE y la aplica por capas
// seguras en el nodo destino (con rollback previo y DryRun opcional).
func (r *VMRunner) RestorePVEHost(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.RestorePVEHostJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	return r.restorePVEHostWithEnv(ctx, creds, payload, defaultPVEHostEnv(), progress)
}

func (r *VMRunner) restorePVEHostWithEnv(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.RestorePVEHostJobPayload, env pveHostEnv,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	start := time.Now()
	dest, err := newUploadDest(ctx, creds, "pve-host", "", "", 0)
	if err != nil {
		return nil, err
	}
	mb, err := dest.getManifest(ctx, payload.ManifestKey)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}
	var manifest pkgimg.Manifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "invalid manifest: " + err.Error()}
	}
	if manifest.Kind != "pve_host" || manifest.PVEHost == nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifest is not a Proxmox host configuration backup"}
	}
	if err := manifest.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifest integrity check failed: " + err.Error()}
	}

	var buf bytes.Buffer
	total := int64(0)
	for _, s := range manifest.Streams {
		total += s.Bytes
	}
	var done int64
	for i, s := range manifest.Streams {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job canceled"}
		}
		if s.Zero || s.Blob == "" {
			continue
		}
		rc, oerr := dest.openObject(ctx, s.Blob)
		if oerr != nil {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: fmt.Sprintf("open segment %s: %v", s.Name, oerr)}
		}
		h := sha256.New()
		n, cerr := io.Copy(io.MultiWriter(&buf, h), rc)
		_ = rc.Close()
		if cerr != nil {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: fmt.Sprintf("read segment %s: %v", s.Name, cerr)}
		}
		if n != s.Bytes {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: fmt.Sprintf("segment %s: got %d bytes, expected %d", s.Name, n, s.Bytes)}
		}
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, s.SHA256) {
			return nil, &CodeError{Code: "E_RESTORE_VERIFY", Message: fmt.Sprintf("segment %s: SHA-256 mismatch", s.Name)}
		}
		done += n
		pct := 10 + ((i + 1) * 50 / maxInt(len(manifest.Streams), 1))
		progress(pct, fmt.Sprintf("downloading host config (%d/%d)", i+1, len(manifest.Streams)), done)
	}

	archiveBytes := buf.Bytes()
	if manifest.PVEHost.ArchiveSHA256 != "" {
		if got := sha256Hex(archiveBytes); !strings.EqualFold(got, manifest.PVEHost.ArchiveSHA256) {
			return nil, &CodeError{Code: "E_RESTORE_VERIFY", Message: "host config archive SHA-256 mismatch"}
		}
	}

	if (manifest.PVEHost != nil && manifest.PVEHost.Encrypted) || isAgeEncrypted(archiveBytes) {
		plain, derr := decryptWithAge(archiveBytes, payload.AgeSecretKey)
		if derr != nil {
			return nil, &CodeError{Code: "E_PVE_HOST_DECRYPT", Message: derr.Error()}
		}
		archiveBytes = plain
	}

	progress(70, "applying Proxmox host configuration layers", done)
	res, err := applyPVEHostArchive(env, archiveBytes, payload.Node, payload.Layers, payload.VMIDMap, payload.DryRun, payload.OperationID)
	if err != nil {
		return nil, &CodeError{Code: "E_PVE_HOST_RESTORE", Message: err.Error()}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	progress(100, "Proxmox host configuration restored", done)
	return json.Marshal(res)
}

// MigratePVEHostSend transmite la configuración del nodo PVE origen en streaming
// hacia el nodo destino vía MigrateRelay.
func (r *VMRunner) MigratePVEHostSend(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVEHostSendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	return r.migratePVEHostSendWithEnv(ctx, stream, payload, defaultPVEHostEnv(), progress)
}

func (r *VMRunner) migratePVEHostSendWithEnv(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVEHostSendJobPayload, env pveHostEnv,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	start := time.Now()
	progress(10, "collecting Proxmox host configuration", 0)
	archiveBytes, info, filesCount, warnings, err := buildPVEHostArchive(env, payload.Node, payload.IncludeSecrets)
	if err != nil {
		return nil, &CodeError{Code: "E_PVE_HOST_BACKUP", Message: err.Error()}
	}
	for _, w := range warnings {
		if r.Log != nil {
			r.Log.Warn(w)
		}
	}
	hdrBytes, _ := json.Marshal(info)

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

	progress(50, "streaming host configuration to destination Proxmox", int64(len(archiveBytes)))
	if _, werr := writeFramedStream(ctx, pw, hdrBytes, bytes.NewReader(archiveBytes), nil); werr != nil {
		_ = pw.CloseWithError(werr)
		<-pushErrCh
		return nil, &CodeError{Code: "E_STREAM", Message: werr.Error()}
	}
	_ = pw.Close()
	if perr := <-pushErrCh; perr != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "relay push failed: " + perr.Error()}
	}
	progress(100, "host configuration streamed", int64(len(archiveBytes)))
	return json.Marshal(contracts.PVEHostBackupResult{
		ArchiveSHA256: sha256Hex(archiveBytes),
		Node:          info.Node,
		PVEVersion:    info.PVEVersion,
		ClusterName:   info.ClusterName,
		Bridges:       info.Bridges,
		Storages:      info.Storages,
		FilesCount:    filesCount,
		BytesTotal:    int64(len(archiveBytes)),
		DurationMS:    time.Since(start).Milliseconds(),
	})
}

// MigratePVEHostRecv recibe la configuración del nodo PVE origen por MigrateRelay
// y aplica las capas seleccionadas de forma segura en el nodo destino.
func (r *VMRunner) MigratePVEHostRecv(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVEHostRecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	return r.migratePVEHostRecvWithEnv(ctx, stream, payload, defaultPVEHostEnv(), progress)
}

func (r *VMRunner) migratePVEHostRecvWithEnv(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVEHostRecvJobPayload, env pveHostEnv,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	start := time.Now()
	progress(10, "waiting for source host configuration stream", 0)
	rc, err := stream.PullMigrateStream(ctx, payload.SessionID)
	if err != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "relay pull failed: " + err.Error()}
	}
	defer rc.Close()

	var buf bytes.Buffer
	if _, _, rerr := readFramedStream(ctx, rc, &buf, nil); rerr != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: rerr.Error()}
	}
	progress(70, "applying host configuration layers", int64(buf.Len()))
	res, aerr := applyPVEHostArchive(env, buf.Bytes(), payload.Node, payload.Layers, nil, payload.DryRun, payload.OperationID)
	if aerr != nil {
		return nil, &CodeError{Code: "E_PVE_HOST_RESTORE", Message: aerr.Error()}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	progress(100, "host configuration applied", int64(buf.Len()))
	return json.Marshal(res)
}

// buildPVEHostArchive recopila los archivos de configuración del nodo PVE y
// genera un archivo tar.zst determinista en memoria.
func buildPVEHostArchive(env pveHostEnv, nodeOverride string, includeSecrets bool) ([]byte, pveHostInfo, int, []string, error) {
	node := strings.TrimSpace(nodeOverride)
	if node == "" && env.hostnameFunc != nil {
		if hn, err := env.hostnameFunc(); err == nil {
			node = strings.Split(strings.TrimSpace(hn), ".")[0]
		}
	}
	if node == "" {
		node = "pve"
	}

	var warnings []string
	info := pveHostInfo{
		Node:       node,
		CapturedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if env.probe != nil {
		if out, err := env.probe(15, "pveversion"); err == nil {
			info.PVEVersion = firstLines(out, 1)
		}
		if out, err := env.probe(20, "pvesm", "status", "--output-format", "json"); err == nil {
			var rows []struct {
				Storage string `json:"storage"`
				Type    string `json:"type"`
				Content string `json:"content"`
				Shared  int    `json:"shared"`
			}
			if json.Unmarshal([]byte(out), &rows) == nil {
				for _, row := range rows {
					info.Storages = append(info.Storages, contracts.PVEStorageSummary{
						Storage: row.Storage,
						Type:    row.Type,
						Content: row.Content,
						Shared:  row.Shared == 1,
					})
				}
			}
		}
		if out, err := env.probe(15, "ip", "-j", "link"); err == nil {
			var links []struct {
				IfName   string `json:"ifname"`
				LinkType string `json:"link_type"`
			}
			if json.Unmarshal([]byte(out), &links) == nil {
				for _, l := range links {
					if strings.HasPrefix(l.IfName, "vmbr") {
						info.Bridges = append(info.Bridges, l.IfName)
					}
				}
				sort.Strings(info.Bridges)
			}
		}
	}

	type archiveEntry struct {
		tarPath string
		data    []byte
		mode    int64
	}
	var entries []archiveEntry
	seen := map[string]bool{}
	addFile := func(tarPath, diskPath string) {
		if seen[tarPath] {
			return
		}
		fi, err := os.Stat(diskPath)
		if err != nil || !fi.Mode().IsRegular() {
			return
		}
		data, err := os.ReadFile(diskPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not read %s: %v", diskPath, err))
			return
		}
		seen[tarPath] = true
		entries = append(entries, archiveEntry{tarPath: tarPath, data: data, mode: int64(fi.Mode().Perm())})
	}
	addTree := func(tarPrefix, rootDir string, skip func(rel string) bool) {
		fi, err := os.Stat(rootDir)
		if err != nil || !fi.IsDir() {
			return
		}
		_ = filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(rootDir, p)
			if rerr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if skip != nil && skip(relSlash) {
				return nil
			}
			addFile(strings.TrimSuffix(tarPrefix, "/")+"/"+relSlash, p)
			return nil
		})
	}

	// 1. /etc/pve (ficheros lógicos de pmxcfs)
	pveSingleFiles := []string{
		"datacenter.cfg", "user.cfg", "domains.cfg", "tfa.cfg",
		"storage.cfg", "jobs.cfg", "notifications.cfg", "replication.cfg",
		"corosync.conf",
	}
	for _, f := range pveSingleFiles {
		addFile("pve/"+f, filepath.Join(env.pveDir, f))
	}
	for _, sub := range []string{"firewall", "sdn", "virtual-guest", "ha", "mapping"} {
		addTree("pve/"+sub, filepath.Join(env.pveDir, sub), nil)
	}
	// Configuración específica del nodo origen (host.fw, config, qemu-server, lxc)
	addTree("pve/nodes/"+node, filepath.Join(env.pveDir, "nodes", node), func(rel string) bool {
		// Excluir certificados TLS locales del nodo origen
		return strings.HasPrefix(rel, "pve-ssl") || strings.HasPrefix(rel, "pveproxy-ssl")
	})
	if includeSecrets {
		addTree("pve/priv/storage", filepath.Join(env.pveDir, "priv", "storage"), nil)
		addFile("pve/priv/token.cfg", filepath.Join(env.pveDir, "priv", "token.cfg"))
	}

	// 2. Ficheros de sistema y red (para DR/staging)
	etcFiles := []string{
		"network/interfaces", "hosts", "hostname", "resolv.conf",
		"fstab", "modules", "sysctl.conf", "vzdump.conf",
	}
	for _, f := range etcFiles {
		addFile("system/etc/"+f, filepath.Join(env.etcDir, filepath.FromSlash(f)))
	}
	for _, sub := range []string{"network/interfaces.d", "modules-load.d", "modprobe.d", "sysctl.d", "cron.d"} {
		addTree("system/etc/"+sub, filepath.Join(env.etcDir, filepath.FromSlash(sub)), nil)
	}
	addTree("system/var/spool/cron/crontabs", env.crontabsDir, nil)

	// 3. Snapshot consistente de config.db vía sqlite3 .backup (si existe)
	if env.clusterDB != "" {
		if _, err := os.Stat(env.clusterDB); err == nil && env.probe != nil {
			tmpDB, terr := os.CreateTemp("", "bdr-pve-config-*.db")
			if terr == nil {
				tmpDBPath := tmpDB.Name()
				_ = tmpDB.Close()
				_ = os.Remove(tmpDBPath)
				if _, berr := env.probe(30, "sqlite3", env.clusterDB, fmt.Sprintf(".backup '%s'", tmpDBPath)); berr == nil {
					addFile("dr/config.db", tmpDBPath)
				} else {
					warnings = append(warnings, fmt.Sprintf("sqlite3 .backup config.db skipped: %v", berr))
				}
				_ = os.Remove(tmpDBPath)
			}
		}
	}

	// Extraer nombre de clúster de corosync.conf si existe
	for _, e := range entries {
		if e.tarPath == "pve/corosync.conf" {
			info.ClusterName = parseCorosyncClusterName(string(e.data))
			break
		}
	}

	// Si no se detectaron bridges vía `ip -j link`, intentar extraerlos de interfaces
	if len(info.Bridges) == 0 {
		for _, e := range entries {
			if e.tarPath == "system/etc/network/interfaces" {
				info.Bridges = parseBridgesFromInterfaces(string(e.data))
				break
			}
		}
	}
	// Si no se detectaron storages vía `pvesm`, extraerlos de storage.cfg
	if len(info.Storages) == 0 {
		for _, e := range entries {
			if e.tarPath == "pve/storage.cfg" {
				for _, sec := range parsePVEStorageConfig(string(e.data)) {
					info.Storages = append(info.Storages, contracts.PVEStorageSummary{
						Storage: sec.ID,
						Type:    sec.Type,
						Shared:  remotePVEStorageTypes[sec.Type],
					})
				}
				break
			}
		}
	}

	infoBytes, _ := json.MarshalIndent(info, "", "  ")
	entries = append(entries, archiveEntry{tarPath: "meta/host-info.json", data: infoBytes, mode: 0o644})
	sort.Slice(entries, func(i, j int) bool { return entries[i].tarPath < entries[j].tarPath })

	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, info, 0, warnings, err
	}
	tw := tar.NewWriter(zw)
	now := time.Now().UTC()
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:    e.tarPath,
			Mode:    mode,
			Size:    int64(len(e.data)),
			ModTime: now,
		}); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, info, 0, warnings, err
		}
		if _, err := tw.Write(e.data); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, info, 0, warnings, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return nil, info, 0, warnings, err
	}
	if err := zw.Close(); err != nil {
		return nil, info, 0, warnings, err
	}
	return out.Bytes(), info, len(entries) - 1, warnings, nil
}

// applyPVEHostArchive extrae el tar.zst y aplica las capas seleccionadas de
// forma segura sobre el nodo destino.
func applyPVEHostArchive(env pveHostEnv, archiveBytes []byte, nodeOverride string,
	layers contracts.PVEHostRestoreLayers, vmidMap map[int]int, dryRun bool, opID string) (contracts.PVEHostRestoreResult, error) {

	dstNode := strings.TrimSpace(nodeOverride)
	if dstNode == "" && env.hostnameFunc != nil {
		if hn, err := env.hostnameFunc(); err == nil {
			dstNode = strings.Split(strings.TrimSpace(hn), ".")[0]
		}
	}
	if dstNode == "" {
		dstNode = "pve"
	}

	zr, err := zstd.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return contracts.PVEHostRestoreResult{}, fmt.Errorf("open zstd archive: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)

	const maxArchiveTotalBytes = 256 << 20
	var totalBytes int64
	files := map[string][]byte{}
	modes := map[string]int64{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return contracts.PVEHostRestoreResult{}, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := normalizeProxSaveArchivePath(strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./"))
		if clean == "" {
			return contracts.PVEHostRestoreResult{}, fmt.Errorf("unsafe tar entry path: %q", hdr.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			return contracts.PVEHostRestoreResult{}, fmt.Errorf("read %s: %w", clean, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxArchiveTotalBytes {
			return contracts.PVEHostRestoreResult{}, fmt.Errorf("archive exceeds max allowed size (%d bytes)", maxArchiveTotalBytes)
		}
		files[clean] = data
		modes[clean] = hdr.Mode
	}

	var info pveHostInfo
	if rawInfo, ok := files["meta/host-info.json"]; ok {
		_ = json.Unmarshal(rawInfo, &info)
	}
	srcNode := info.Node
	if srcNode == "" {
		if hnBytes, ok := files["system/etc/hostname"]; ok {
			srcNode = strings.Split(strings.TrimSpace(string(hnBytes)), ".")[0]
		}
	}
	if srcNode == "" {
		for k := range files {
			if strings.HasPrefix(k, "pve/nodes/") && strings.HasSuffix(k, "/host.fw") {
				rest := strings.TrimPrefix(k, "pve/nodes/")
				if idx := strings.IndexByte(rest, '/'); idx > 0 {
					srcNode = rest[:idx]
					break
				}
			}
		}
	}

	res := contracts.PVEHostRestoreResult{
		Node:   dstNode,
		DryRun: dryRun,
	}

	// Rollback local automático antes de tocar /etc/pve.
	if !dryRun && env.backupDir != "" {
		rbPath, rerr := createPVEPreRestoreRollback(env)
		if rerr != nil {
			res.Warnings = append(res.Warnings, "could not create pre-restore rollback: "+rerr.Error())
		} else if rbPath != "" {
			res.RollbackArchive = rbPath
		}
	}

	writeTarget := func(dstPath string, data []byte, perm os.FileMode) error {
		if dryRun {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dstPath, data, perm)
	}

	// Orden determinista de ficheros.
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	// 1. UsersACLs
	for _, p := range paths {
		if p == "pve/user.cfg" || p == "pve/domains.cfg" || p == "pve/tfa.cfg" || p == "pve/priv/token.cfg" {
			if !layers.UsersACLs {
				res.SkippedFiles = append(res.SkippedFiles, p)
				continue
			}
			rel := strings.TrimPrefix(p, "pve/")
			perm := os.FileMode(0o640)
			if strings.HasPrefix(rel, "priv/") {
				perm = 0o600
			}
			if err := writeTarget(filepath.Join(env.pveDir, filepath.FromSlash(rel)), files[p], perm); err != nil {
				return res, err
			}
			res.AppliedFiles = append(res.AppliedFiles, p)
		}
	}

	// 2. Datacenter
	for _, p := range paths {
		if p == "pve/datacenter.cfg" || p == "pve/notifications.cfg" || strings.HasPrefix(p, "pve/virtual-guest/") {
			if !layers.Datacenter {
				res.SkippedFiles = append(res.SkippedFiles, p)
				continue
			}
			rel := strings.TrimPrefix(p, "pve/")
			if err := writeTarget(filepath.Join(env.pveDir, filepath.FromSlash(rel)), files[p], 0o640); err != nil {
				return res, err
			}
			res.AppliedFiles = append(res.AppliedFiles, p)
		}
	}

	// 3. Firewall (cluster.fw, nodes/<src>/host.fw -> nodes/<dst>/host.fw, firewall/<vmid>.fw)
	for _, p := range paths {
		isClusterFW := p == "pve/firewall/cluster.fw"
		isGuestFW := strings.HasPrefix(p, "pve/firewall/") && strings.HasSuffix(p, ".fw") && !isClusterFW
		isHostFW := srcNode != "" && p == "pve/nodes/"+srcNode+"/host.fw"
		if !isClusterFW && !isGuestFW && !isHostFW {
			continue
		}
		if !layers.Firewall {
			res.SkippedFiles = append(res.SkippedFiles, p)
			continue
		}
		var dstRel string
		switch {
		case isClusterFW:
			dstRel = "firewall/cluster.fw"
		case isHostFW:
			dstRel = "nodes/" + dstNode + "/host.fw"
		case isGuestFW:
			base := strings.TrimSuffix(strings.TrimPrefix(p, "pve/firewall/"), ".fw")
			if vmid, perr := strconv.Atoi(base); perr == nil && vmidMap != nil {
				if mapped, ok := vmidMap[vmid]; ok && mapped > 0 {
					base = strconv.Itoa(mapped)
				}
			}
			dstRel = "firewall/" + base + ".fw"
		}
		if err := writeTarget(filepath.Join(env.pveDir, filepath.FromSlash(dstRel)), files[p], 0o640); err != nil {
			return res, err
		}
		res.AppliedFiles = append(res.AppliedFiles, p)
	}

	// 4. RemoteStorages: merge seguro de nfs/cifs/pbs/iscsi... sin tocar storages locales
	if srcCfg, ok := files["pve/storage.cfg"]; ok {
		if !layers.RemoteStorages {
			res.SkippedFiles = append(res.SkippedFiles, "pve/storage.cfg")
		} else {
			dstCfgPath := filepath.Join(env.pveDir, "storage.cfg")
			var existingRaw []byte
			if b, rerr := os.ReadFile(dstCfgPath); rerr == nil {
				existingRaw = b
			}
			mergedRaw, mergedIDs, skippedLocal, skippedExisting := mergePVEStorageConfig(string(existingRaw), string(srcCfg))
			res.MergedStorages = mergedIDs
			res.SkippedLocalStorages = skippedLocal
			if len(skippedLocal) > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("skipped local storages from source (%s): remap guest disks to destination storages", strings.Join(skippedLocal, ", ")))
			}
			if len(skippedExisting) > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("kept existing destination storages unchanged (%s)", strings.Join(skippedExisting, ", ")))
			}
			if len(mergedIDs) > 0 {
				if err := writeTarget(dstCfgPath, []byte(mergedRaw), 0o640); err != nil {
					return res, err
				}
				res.AppliedFiles = append(res.AppliedFiles, "pve/storage.cfg")
				for _, id := range mergedIDs {
					pwKey := "pve/priv/storage/" + id + ".pw"
					if pwData, hasPW := files[pwKey]; hasPW {
						if err := writeTarget(filepath.Join(env.pveDir, "priv", "storage", id+".pw"), pwData, 0o600); err != nil {
							return res, err
						}
						res.AppliedFiles = append(res.AppliedFiles, pwKey)
					}
				}
			}
		}
	}

	// 5. SDN
	sdnApplied := false
	for _, p := range paths {
		if strings.HasPrefix(p, "pve/sdn/") {
			if !layers.SDN {
				res.SkippedFiles = append(res.SkippedFiles, p)
				continue
			}
			rel := strings.TrimPrefix(p, "pve/")
			if err := writeTarget(filepath.Join(env.pveDir, filepath.FromSlash(rel)), files[p], 0o640); err != nil {
				return res, err
			}
			res.AppliedFiles = append(res.AppliedFiles, p)
			sdnApplied = true
		}
	}
	if sdnApplied && !dryRun && env.probe != nil {
		if _, serr := env.probe(30, "pvesh", "set", "/cluster/sdn"); serr != nil {
			res.Warnings = append(res.Warnings, "pvesh set /cluster/sdn failed: "+firstLines(serr.Error(), 1))
		}
	}

	// 6. BackupJobs
	if data, ok := files["pve/jobs.cfg"]; ok {
		if !layers.BackupJobs {
			res.SkippedFiles = append(res.SkippedFiles, "pve/jobs.cfg")
		} else {
			if err := writeTarget(filepath.Join(env.pveDir, "jobs.cfg"), data, 0o640); err != nil {
				return res, err
			}
			res.AppliedFiles = append(res.AppliedFiles, "pve/jobs.cfg")
		}
	}

	// 7. StageSystemFiles: deposita red, fstab, modprobe, corosync.conf y config.db en staging
	if layers.StageSystemFiles && env.backupDir != "" {
		stageID := opID
		if stageID == "" {
			stageID = time.Now().UTC().Format("20060102T150405Z")
		}
		stageDir := filepath.Join(env.backupDir, "bdr-pve-restore", stageID)
		res.StagedDir = stageDir
		stagedCount := 0
		for _, p := range paths {
			if strings.HasPrefix(p, "system/") || strings.HasPrefix(p, "dr/") || p == "pve/corosync.conf" || p == "pve/storage.cfg" {
				if err := writeTarget(filepath.Join(stageDir, filepath.FromSlash(p)), files[p], 0o600); err != nil {
					return res, err
				}
				stagedCount++
			}
		}
		if stagedCount > 0 {
			readme := fmt.Sprintf(
				"BDR Proxmox Host Restore Staging (%s)\nSource node: %s -> Target node: %s\n\n"+
					"System/network files (system/etc/network/interfaces, fstab, modprobe.d, corosync.conf, dr/config.db)\n"+
					"are staged here safely and were NOT applied automatically to avoid breaking management connectivity\n"+
					"or causing cluster split-brain. Review and apply manually only if required.\n",
				time.Now().UTC().Format(time.RFC3339), srcNode, dstNode)
			_ = writeTarget(filepath.Join(stageDir, "README.txt"), []byte(readme), 0o644)
		}
	}

	return res, nil
}

func createPVEPreRestoreRollback(env pveHostEnv) (string, error) {
	if _, err := os.Stat(env.pveDir); err != nil {
		return "", nil
	}
	if err := os.MkdirAll(env.backupDir, 0o700); err != nil {
		return "", err
	}
	rbPath := filepath.Join(env.backupDir, fmt.Sprintf("bdr-pve-pre-restore-%s.tar.zst", time.Now().UTC().Format("20060102T150405Z")))
	f, err := os.OpenFile(rbPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	zw, err := zstd.NewWriter(f, zstd.WithEncoderConcurrency(1))
	if err != nil {
		_ = f.Close()
		return "", err
	}
	tw := tar.NewWriter(zw)
	_ = filepath.WalkDir(env.pveDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(env.pveDir, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if strings.HasPrefix(relSlash, "priv/authkey") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		_ = tw.WriteHeader(&tar.Header{
			Name:    "pve/" + relSlash,
			Mode:    0o600,
			Size:    int64(len(data)),
			ModTime: time.Now().UTC(),
		})
		_, _ = tw.Write(data)
		return nil
	})
	_ = tw.Close()
	_ = zw.Close()
	_ = f.Close()
	return rbPath, nil
}

type pveStorageSection struct {
	Type string
	ID   string
	Raw  string
}

// parsePVEStorageConfig divide un storage.cfg de Proxmox en secciones INI.
func parsePVEStorageConfig(raw string) []pveStorageSection {
	var out []pveStorageSection
	var cur *pveStorageSection
	var buf strings.Builder
	flush := func() {
		if cur != nil {
			cur.Raw = strings.TrimRight(buf.String(), "\r\n") + "\n"
			out = append(out, *cur)
			cur = nil
			buf.Reset()
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			if cur != nil && trimmed != "" {
				buf.WriteString(line)
				buf.WriteByte('\n')
			}
			continue
		}
		isIndented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		if !isIndented {
			if typ, id, ok := strings.Cut(trimmed, ":"); ok {
				flush()
				cur = &pveStorageSection{
					Type: strings.ToLower(strings.TrimSpace(typ)),
					ID:   strings.TrimSpace(id),
				}
				buf.WriteString(trimmed)
				buf.WriteByte('\n')
				continue
			}
		}
		if cur != nil {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()
	return out
}

// mergePVEStorageConfig añade de forma segura los storages remotos del origen
// que no existan aún en destino, omitiendo storages locales y sin sobrescribir
// los existentes.
func mergePVEStorageConfig(existingRaw, srcRaw string) (merged string, mergedIDs, skippedLocal, skippedExisting []string) {
	dstSections := parsePVEStorageConfig(existingRaw)
	exists := make(map[string]bool, len(dstSections))
	for _, s := range dstSections {
		exists[s.ID] = true
	}

	var out strings.Builder
	if strings.TrimSpace(existingRaw) != "" {
		out.WriteString(strings.TrimRight(strings.ReplaceAll(existingRaw, "\r\n", "\n"), "\n"))
		out.WriteString("\n")
	}

	for _, sec := range parsePVEStorageConfig(srcRaw) {
		if localPVEStorageTypes[sec.Type] || !remotePVEStorageTypes[sec.Type] {
			skippedLocal = append(skippedLocal, sec.ID)
			continue
		}
		if exists[sec.ID] {
			skippedExisting = append(skippedExisting, sec.ID)
			continue
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(sec.Raw)
		mergedIDs = append(mergedIDs, sec.ID)
		exists[sec.ID] = true
	}
	return out.String(), mergedIDs, skippedLocal, skippedExisting
}

func parseCorosyncClusterName(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "cluster_name:"); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func parseBridgesFromInterfaces(raw string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[0] == "iface" && strings.HasPrefix(fields[1], "vmbr") {
			if !seen[fields[1]] {
				seen[fields[1]] = true
				out = append(out, fields[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// --- Framing binario para streaming directo (Host Config y LXC sobre MigrateRelay) ---

// writeFramedStream escribe:
//   - uint32(len(header)) + header
//   - secuencia de bloques: uint32(len(chunk)) + chunk (chunk <= 256 KiB)
//   - uint32(0) como marca de fin + 32 bytes SHA-256 del payload completo.
func writeFramedStream(ctx context.Context, w io.Writer, header []byte, src io.Reader, onBytes func(total int64)) (string, error) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(header)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return "", err
	}
	if len(header) > 0 {
		if _, err := w.Write(header); err != nil {
			return "", err
		}
	}

	h := sha256.New()
	buf := make([]byte, 256<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			binary.BigEndian.PutUint32(lenBuf[:], uint32(n))
			if _, err := w.Write(lenBuf[:]); err != nil {
				return "", err
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return "", err
			}
			total += int64(n)
			if onBytes != nil {
				onBytes(total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	binary.BigEndian.PutUint32(lenBuf[:], 0)
	if _, err := w.Write(lenBuf[:]); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	if _, err := w.Write(sum); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

// readFramedStream lee un stream escrito por writeFramedStream hacia dst,
// verificando la integridad SHA-256 completa al finalizar.
func readFramedStream(ctx context.Context, r io.Reader, dst io.Writer, onBytes func(total int64)) (header []byte, shaHex string, err error) {
	br := bufio.NewReaderSize(r, 256<<10)
	var lenBuf [4]byte
	if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
		return nil, "", fmt.Errorf("read stream header length: %w", err)
	}
	hdrLen := binary.BigEndian.Uint32(lenBuf[:])
	if hdrLen > 16<<20 {
		return nil, "", fmt.Errorf("stream header too large (%d bytes)", hdrLen)
	}
	if hdrLen > 0 {
		header = make([]byte, hdrLen)
		if _, err := io.ReadFull(br, header); err != nil {
			return nil, "", fmt.Errorf("read stream header: %w", err)
		}
	}

	h := sha256.New()
	buf := make([]byte, 256<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return nil, "", fmt.Errorf("read stream chunk length: %w", err)
		}
		n := int(binary.BigEndian.Uint32(lenBuf[:]))
		if n == 0 {
			break
		}
		if n > len(buf) {
			buf = make([]byte, n)
		}
		if _, err := io.ReadFull(br, buf[:n]); err != nil {
			return nil, "", fmt.Errorf("read stream chunk: %w", err)
		}
		h.Write(buf[:n])
		if _, err := dst.Write(buf[:n]); err != nil {
			return nil, "", fmt.Errorf("write stream chunk: %w", err)
		}
		total += int64(n)
		if onBytes != nil {
			onBytes(total)
		}
	}

	var wantSum [32]byte
	if _, err := io.ReadFull(br, wantSum[:]); err != nil {
		return nil, "", fmt.Errorf("read stream SHA-256 trailer: %w", err)
	}
	gotSum := h.Sum(nil)
	if !bytes.Equal(gotSum, wantSum[:]) {
		return nil, "", fmt.Errorf("stream SHA-256 mismatch (%s != %s)", hex.EncodeToString(gotSum), hex.EncodeToString(wantSum[:]))
	}
	return header, hex.EncodeToString(gotSum), nil
}
