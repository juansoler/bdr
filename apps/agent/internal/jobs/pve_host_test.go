package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

type pipeMigrateStream struct {
	pr *io.PipeReader
	pw *io.PipeWriter
}

func newPipeMigrateStream() *pipeMigrateStream {
	pr, pw := io.Pipe()
	return &pipeMigrateStream{pr: pr, pw: pw}
}

func (p *pipeMigrateStream) PushMigrateStream(ctx context.Context, sessionID string, body io.Reader) error {
	_, err := io.Copy(p.pw, body)
	if err != nil {
		_ = p.pw.CloseWithError(err)
		return err
	}
	return p.pw.Close()
}

func (p *pipeMigrateStream) PullMigrateStream(ctx context.Context, sessionID string) (io.ReadCloser, error) {
	return p.pr, nil
}

func seedFakePVEHost(t *testing.T, root, node string) pveHostEnv {
	t.Helper()
	pveDir := filepath.Join(root, "etc", "pve")
	etcDir := filepath.Join(root, "etc")
	cronDir := filepath.Join(root, "var", "spool", "cron", "crontabs")
	backupDir := filepath.Join(root, "var", "backups")

	mustWrite := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(filepath.Join(pveDir, "datacenter.cfg"), "keyboard: es\n")
	mustWrite(filepath.Join(pveDir, "user.cfg"), "user:admin@pve:1:0::::::\n")
	mustWrite(filepath.Join(pveDir, "domains.cfg"), "pam: pam\n")
	mustWrite(filepath.Join(pveDir, "storage.cfg"),
		"dir: local\n\tpath /var/lib/vz\n\tcontent iso,vztmpl\n\n"+
			"zfspool: local-zfs\n\tpool rpool/data\n\tcontent images,rootdir\n\n"+
			"nfs: nas-backups\n\texport /export/bdr\n\tpath /mnt/pve/nas-backups\n\tserver 10.0.0.5\n\tcontent backup,iso\n\n"+
			"cifs: smb-iso\n\tserver 10.0.0.6\n\tshare iso\n\tusername backup\n\tcontent iso\n")
	mustWrite(filepath.Join(pveDir, "priv", "storage", "cifs-smb-iso.pw"), "secret123\n")
	mustWrite(filepath.Join(pveDir, "priv", "storage", "smb-iso.pw"), "secret123\n")
	mustWrite(filepath.Join(pveDir, "firewall", "cluster.fw"), "[OPTIONS]\nenable: 1\n")
	mustWrite(filepath.Join(pveDir, "firewall", "100.fw"), "[OPTIONS]\nenable: 1\n")
	mustWrite(filepath.Join(pveDir, "nodes", node, "host.fw"), "[OPTIONS]\nlog_level_in: info\n")
	mustWrite(filepath.Join(pveDir, "corosync.conf"), "totem {\n  cluster_name: mycluster\n}\n")
	mustWrite(filepath.Join(etcDir, "network", "interfaces"), "auto vmbr0\niface vmbr0 inet static\n\taddress 10.0.0.10/24\nauto vmbr1\niface vmbr1 inet manual\n")
	mustWrite(filepath.Join(etcDir, "hosts"), "127.0.0.1 localhost\n")
	mustWrite(filepath.Join(etcDir, "fstab"), "# fstab\n")
	mustWrite(filepath.Join(cronDir, "root"), "0 3 * * * echo ok\n")

	return pveHostEnv{
		pveDir:      pveDir,
		etcDir:      etcDir,
		crontabsDir: cronDir,
		backupDir:   backupDir,
		hostnameFunc: func() (string, error) {
			return node + ".local", nil
		},
		probe: func(timeoutSec int, name string, args ...string) (string, error) {
			if name == "pveversion" {
				return "pve-manager/8.3.0/abc", nil
			}
			return "", nil
		},
	}
}

func TestPVEHostBackupAndLayeredRestore(t *testing.T) {
	srcRoot := filepath.Join(t.TempDir(), "src")
	dstRoot := filepath.Join(t.TempDir(), "dst")
	repoDir := filepath.Join(t.TempDir(), "repo")

	srcEnv := seedFakePVEHost(t, srcRoot, "pve1")

	// Destino PVE nuevo vacío con su propio local-lvm y su propia IP de gestión
	dstPveDir := filepath.Join(dstRoot, "etc", "pve")
	dstEtcDir := filepath.Join(dstRoot, "etc")
	_ = os.MkdirAll(dstPveDir, 0o755)
	_ = os.MkdirAll(filepath.Join(dstEtcDir, "network"), 0o755)
	_ = os.WriteFile(filepath.Join(dstPveDir, "storage.cfg"),
		[]byte("lvmthin: local-lvm\n\tvgname pve\n\tthinpool data\n\tcontent images,rootdir\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dstEtcDir, "network", "interfaces"),
		[]byte("auto vmbr0\niface vmbr0 inet static\n\taddress 10.0.0.99/24\n"), 0o644)

	dstEnv := pveHostEnv{
		pveDir:       dstPveDir,
		etcDir:       dstEtcDir,
		crontabsDir:  filepath.Join(dstRoot, "var", "spool", "cron", "crontabs"),
		backupDir:    filepath.Join(dstRoot, "var", "backups"),
		hostnameFunc: func() (string, error) { return "pve2", nil },
	}

	runner := &VMRunner{DataDir: t.TempDir(), Log: logging.New("error"), AgentID: "ag-pve1"}
	creds := &contracts.RepositoryCredentials{Kind: contracts.RepoKindFilesystem, Path: repoDir}

	rawRes, err := runner.backupPVEHostWithEnv(context.Background(), creds, contracts.BackupPVEHostJobPayload{
		InstanceID:      "pve-inst-1",
		Node:            "pve1",
		StorageTargetID: "st-1",
		IncludeSecrets:  true,
	}, srcEnv, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("backupPVEHostWithEnv: %v", err)
	}
	var bkRes contracts.PVEHostBackupResult
	if err := json.Unmarshal(rawRes, &bkRes); err != nil {
		t.Fatalf("unmarshal backup result: %v", err)
	}
	if bkRes.ManifestKey == "" || bkRes.ArchiveSHA256 == "" || bkRes.FilesCount == 0 {
		t.Fatalf("unexpected backup result: %+v", bkRes)
	}
	if bkRes.ClusterName != "mycluster" || len(bkRes.Bridges) != 2 {
		t.Fatalf("expected cluster mycluster and 2 bridges, got %+v", bkRes)
	}

	// DryRun primero: no debe modificar el destino
	layers := contracts.DefaultPVEHostRestoreLayers()
	dryRaw, err := runner.restorePVEHostWithEnv(context.Background(), creds, contracts.RestorePVEHostJobPayload{
		InstanceID:      "pve-inst-2",
		Node:            "pve2",
		ManifestKey:     bkRes.ManifestKey,
		StorageTargetID: "st-1",
		Layers:          layers,
		VMIDMap:         map[int]int{100: 200},
		DryRun:          true,
		OperationID:     "op-dry",
	}, dstEnv, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("restore DryRun: %v", err)
	}
	var dryRes contracts.PVEHostRestoreResult
	_ = json.Unmarshal(dryRaw, &dryRes)
	if !dryRes.DryRun || len(dryRes.MergedStorages) != 2 {
		t.Fatalf("unexpected dryRun result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(dstPveDir, "user.cfg")); err == nil {
		t.Fatal("DryRun must not write user.cfg")
	}

	// Restore real
	restRaw, err := runner.restorePVEHostWithEnv(context.Background(), creds, contracts.RestorePVEHostJobPayload{
		InstanceID:      "pve-inst-2",
		Node:            "pve2",
		ManifestKey:     bkRes.ManifestKey,
		StorageTargetID: "st-1",
		Layers:          layers,
		VMIDMap:         map[int]int{100: 200},
		DryRun:          false,
		OperationID:     "op-1",
	}, dstEnv, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("restorePVEHostWithEnv: %v", err)
	}
	var restRes contracts.PVEHostRestoreResult
	_ = json.Unmarshal(restRaw, &restRes)
	if restRes.RollbackArchive == "" {
		t.Fatal("expected rollback archive to be created")
	}

	// Verificar:
	// 1. user.cfg, datacenter.cfg, cluster.fw, nodes/pve2/host.fw, firewall/200.fw aplicados
	if _, err := os.Stat(filepath.Join(dstPveDir, "user.cfg")); err != nil {
		t.Fatalf("user.cfg missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstPveDir, "nodes", "pve2", "host.fw")); err != nil {
		t.Fatalf("nodes/pve2/host.fw missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstPveDir, "firewall", "200.fw")); err != nil {
		t.Fatalf("remapped firewall/200.fw missing: %v", err)
	}
	// 2. storage.cfg conserva local-lvm y añade nas-backups + smb-iso, omitiendo local-zfs
	stRaw, _ := os.ReadFile(filepath.Join(dstPveDir, "storage.cfg"))
	stStr := string(stRaw)
	if !strings.Contains(stStr, "lvmthin: local-lvm") || !strings.Contains(stStr, "nfs: nas-backups") || !strings.Contains(stStr, "cifs: smb-iso") {
		t.Fatalf("unexpected merged storage.cfg:\n%s", stStr)
	}
	if strings.Contains(stStr, "local-zfs") {
		t.Fatalf("local-zfs must not be merged into destination:\n%s", stStr)
	}
	if _, err := os.Stat(filepath.Join(dstPveDir, "priv", "storage", "smb-iso.pw")); err != nil {
		t.Fatalf("expected smb-iso.pw secret to be copied: %v", err)
	}
	// 3. /etc/network/interfaces del destino NO fue sobrescrito; el del origen quedó en staging
	dstIfaces, _ := os.ReadFile(filepath.Join(dstEtcDir, "network", "interfaces"))
	if !strings.Contains(string(dstIfaces), "10.0.0.99") {
		t.Fatalf("destination network interfaces was overwritten! got:\n%s", string(dstIfaces))
	}
	if _, err := os.Stat(filepath.Join(restRes.StagedDir, "system", "etc", "network", "interfaces")); err != nil {
		t.Fatalf("expected staged source interfaces in %s: %v", restRes.StagedDir, err)
	}
}

func TestPVEHostDirectMigrationStream(t *testing.T) {
	srcRoot := filepath.Join(t.TempDir(), "src")
	dstRoot := filepath.Join(t.TempDir(), "dst")
	srcEnv := seedFakePVEHost(t, srcRoot, "pve1")
	dstEnv := pveHostEnv{
		pveDir:       filepath.Join(dstRoot, "etc", "pve"),
		etcDir:       filepath.Join(dstRoot, "etc"),
		backupDir:    filepath.Join(dstRoot, "var", "backups"),
		hostnameFunc: func() (string, error) { return "pve2", nil },
	}
	_ = os.MkdirAll(dstEnv.pveDir, 0o755)

	stream := newPipeMigrateStream()
	runner := &VMRunner{DataDir: t.TempDir(), Log: logging.New("error")}

	errCh := make(chan error, 1)
	go func() {
		_, serr := runner.migratePVEHostSendWithEnv(context.Background(), stream, contracts.MigratePVEHostSendJobPayload{
			InstanceID:     "pve-1",
			Node:           "pve1",
			SessionID:      "sess-1",
			IncludeSecrets: true,
		}, srcEnv, func(int, string, int64) {})
		errCh <- serr
	}()

	rawRecv, rerr := runner.migratePVEHostRecvWithEnv(context.Background(), stream, contracts.MigratePVEHostRecvJobPayload{
		InstanceID:  "pve-2",
		Node:        "pve2",
		SessionID:   "sess-1",
		Layers:      contracts.DefaultPVEHostRestoreLayers(),
		OperationID: "op-mig-1",
	}, dstEnv, func(int, string, int64) {})
	if rerr != nil {
		t.Fatalf("migratePVEHostRecvWithEnv: %v", rerr)
	}
	if serr := <-errCh; serr != nil {
		t.Fatalf("migratePVEHostSendWithEnv: %v", serr)
	}
	var res contracts.PVEHostRestoreResult
	if err := json.Unmarshal(rawRecv, &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(res.AppliedFiles) == 0 {
		t.Fatal("expected applied files in direct host migration")
	}
}

func TestFramedStreamSHA256Verification(t *testing.T) {
	payload := bytes.Repeat([]byte("proxmox-bdr-stream-"), 50000)
	var wire bytes.Buffer
	wantSHA, err := writeFramedStream(context.Background(), &wire, []byte(`{"ok":true}`), bytes.NewReader(payload), nil)
	if err != nil {
		t.Fatalf("writeFramedStream: %v", err)
	}
	var out bytes.Buffer
	hdr, gotSHA, err := readFramedStream(context.Background(), bytes.NewReader(wire.Bytes()), &out, nil)
	if err != nil {
		t.Fatalf("readFramedStream: %v", err)
	}
	if string(hdr) != `{"ok":true}` || gotSHA != wantSHA || !bytes.Equal(out.Bytes(), payload) {
		t.Fatal("framed stream roundtrip mismatch")
	}

	// Corromper 1 byte del SHA-256 final
	corrupt := append([]byte(nil), wire.Bytes()...)
	corrupt[len(corrupt)-1] ^= 0xff
	out.Reset()
	if _, _, err := readFramedStream(context.Background(), bytes.NewReader(corrupt), &out, nil); err == nil {
		t.Fatal("expected SHA-256 mismatch error")
	}
}

func TestAgeEncryptDecryptRoundtrip(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("generate x25519 identity: %v", err)
	}
	payload := []byte("proxsave-tar-zst-payload-bytes")

	enc, err := encryptWithAge(payload, id.Recipient().String())
	if err != nil {
		t.Fatalf("encryptWithAge x25519: %v", err)
	}
	if !isAgeEncrypted(enc) {
		t.Fatal("expected isAgeEncrypted=true for X25519 ciphertext")
	}
	dec, err := decryptWithAge(enc, id.String())
	if err != nil {
		t.Fatalf("decryptWithAge x25519: %v", err)
	}
	if !bytes.Equal(dec, payload) {
		t.Fatalf("x25519 roundtrip mismatch: got %q", dec)
	}

	// Passphrase (scrypt) roundtrip
	encPass, err := encryptWithAge(payload, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("encryptWithAge passphrase: %v", err)
	}
	if !isAgeEncrypted(encPass) {
		t.Fatal("expected isAgeEncrypted=true for scrypt ciphertext")
	}
	decPass, err := decryptWithAge(encPass, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("decryptWithAge passphrase: %v", err)
	}
	if !bytes.Equal(decPass, payload) {
		t.Fatalf("passphrase roundtrip mismatch: got %q", decPass)
	}
	if _, err := decryptWithAge(encPass, "wrong-passphrase"); err == nil {
		t.Fatal("expected error with wrong passphrase")
	}
}

func TestProxSaveArchiveLayoutAndSafeRestore(t *testing.T) {
	staging := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(staging, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("etc/hostname", "pve-src\n")
	mustWrite("etc/pve/user.cfg", "user:ops@pve:1:0:::\n")
	mustWrite("etc/pve/datacenter.cfg", "keyboard: es\n")
	mustWrite("etc/pve/storage.cfg", "dir: local\n\tpath /var/lib/vz\n\nnfs: nas01\n\tserver 10.0.0.5\n\texport /tank\n")
	mustWrite("etc/network/interfaces", "auto vmbr0\niface vmbr0 inet static\n\taddress 10.0.0.10/24\n")
	mustWrite("var/lib/proxsave-info/packages.txt", "pve-manager 8.2\n")

	archiveBytes, count, err := packDirToTarZst(staging)
	if err != nil {
		t.Fatalf("packDirToTarZst: %v", err)
	}
	if count != 6 {
		t.Fatalf("expected 6 files, got %d", count)
	}

	dstRoot := t.TempDir()
	dstEnv := pveHostEnv{
		pveDir:    filepath.Join(dstRoot, "etc/pve"),
		etcDir:    filepath.Join(dstRoot, "etc"),
		backupDir: filepath.Join(dstRoot, "var/backups"),
		hostnameFunc: func() (string, error) {
			return "pve-dst", nil
		},
	}
	if err := os.MkdirAll(dstEnv.pveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstEnv.etcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstEnv.etcDir, "network-keep"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	layers := contracts.DefaultPVEHostRestoreLayers()
	layers.StageSystemFiles = true

	// Dry-run must not write anything
	dryRes, err := applyPVEHostArchive(dstEnv, archiveBytes, "", layers, nil, true, "op-dry")
	if err != nil {
		t.Fatalf("dry-run applyPVEHostArchive: %v", err)
	}
	if !dryRes.DryRun || len(dryRes.AppliedFiles) == 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(dstEnv.pveDir, "user.cfg")); !os.IsNotExist(err) {
		t.Fatal("dry-run should not have written user.cfg")
	}

	// Real SAFE apply
	res, err := applyPVEHostArchive(dstEnv, archiveBytes, "", layers, nil, false, "op-real")
	if err != nil {
		t.Fatalf("applyPVEHostArchive: %v", err)
	}
	if res.RollbackArchive == "" {
		t.Fatal("expected rollback archive to be created")
	}
	if b, err := os.ReadFile(filepath.Join(dstEnv.pveDir, "user.cfg")); err != nil || !strings.Contains(string(b), "ops@pve") {
		t.Fatalf("user.cfg not restored: err=%v body=%q", err, string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dstEnv.pveDir, "storage.cfg")); err != nil || !strings.Contains(string(b), "nfs: nas01") || strings.Contains(string(b), "dir: local") {
		t.Fatalf("expected remote storage merge without local storage, got: %q (err=%v)", string(b), err)
	}
	if _, err := os.Stat(filepath.Join(res.StagedDir, "system/etc/network/interfaces")); err != nil {
		t.Fatalf("expected network interfaces in staging dir %s: %v", res.StagedDir, err)
	}
}
