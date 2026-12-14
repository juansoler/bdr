// Tests de laboratorio del ciclo full+incremental CBT (fase 8) contra ESXi
// REAL, a nivel de job del agente. Opt-in: se saltan sin las variables
//
//	BDR_VMWARE_LAB_URL / BDR_VMWARE_LAB_USER / BDR_VMWARE_LAB_PASS
//	BDR_VMWARE_LAB_INSECURE=1  (TLS sin verificación, lab)
//	BDR_VMWARE_LAB_VM    moref o nombre de la VM APAGADA de prueba
//	BDR_VMWARE_LAB_REPO  JSON de contracts.RepositoryCredentials del destino
//
// Las credenciales NUNCA se guardan en el repositorio. Acepta la degradación
// DECLARADA a full (cbt_fallback) si el host no da CBT; lo que no acepta es
// un incremental sin ChangeIds ni una degradación silenciosa.
package jobs

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/vmware/govmomi/vim25/soap"
)

func labJobsCreds(t *testing.T) (*contracts.VMwareCredentials, vmware.Config) {
	t.Helper()
	url := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_URL"))
	user := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_USER"))
	pass := os.Getenv("BDR_VMWARE_LAB_PASS")
	if url == "" || user == "" || pass == "" {
		t.Skip("laboratorio no configurado (BDR_VMWARE_LAB_URL/USER/PASS)")
	}
	if !strings.Contains(url, "/sdk") {
		url = strings.TrimRight(url, "/") + "/sdk"
	}
	creds := &contracts.VMwareCredentials{
		InstanceID: "lab", URL: url, Username: user, Password: pass,
		VerifyTLS: true, Type: contracts.VMwareTypeESXi,
	}
	cfg := vmware.Config{URL: url, Username: user, Password: pass, Timeout: 10 * time.Minute}
	if os.Getenv("BDR_VMWARE_LAB_INSECURE") == "1" {
		cfg.VerifyTLS = false
		creds.VerifyTLS = false
		return creds, cfg
	}
	// Pinning por huella SHA-1 (los ESXi standalone no emiten IP SANs).
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(url, "/"), "https://"), "/sdk")
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	conn, err := tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dial para la huella: %v", err)
	}
	chain := conn.ConnectionState().PeerCertificates
	conn.Close()
	if len(chain) == 0 {
		t.Fatal("sin certificado en el handshake del lab")
	}
	cfg.Thumbprint = soap.ThumbprintSHA1(chain[0])
	creds.Thumbprint = cfg.Thumbprint
	return creds, cfg
}

func labJobsVM(t *testing.T, ctx context.Context, cfg vmware.Config) *contracts.VMwareVM {
	t.Helper()
	c, err := vmware.NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if want := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM")); want != "" {
		for i := range inv.VMs {
			if inv.VMs[i].MoRefID == want || inv.VMs[i].Name == want {
				return &inv.VMs[i]
			}
		}
		t.Fatalf("la VM %q no está en el inventario", want)
	}
	for i := range inv.VMs {
		if inv.VMs[i].PowerState == "poweredOff" && len(inv.VMs[i].Disks) > 0 {
			return &inv.VMs[i]
		}
	}
	t.Skip("no hay VM APAGADA con discos en el lab: apaga una o fija BDR_VMWARE_LAB_VM")
	return nil
}

// TestLabVMwareIncrementalBackup: full con CBT → incremental encadenado.
// Requiere BDR_VMWARE_LAB_REPO (destino de almacenamiento real).
func TestLabVMwareIncrementalBackup(t *testing.T) {
	credsVM, cfg := labJobsCreds(t)
	repoJSON := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_REPO"))
	if repoJSON == "" {
		t.Skip("BDR_VMWARE_LAB_REPO no configurado (credenciales del destino)")
	}
	var creds contracts.RepositoryCredentials
	if err := json.Unmarshal([]byte(repoJSON), &creds); err != nil {
		t.Fatalf("BDR_VMWARE_LAB_REPO no es JSON de RepositoryCredentials: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	vm := labJobsVM(t, ctx, cfg)

	runner := NewVMwareRunner("lab", newDiscardLogger(t))
	runner.AgentID = "lab-cbt"
	progress := func(percent int, msg string, bytesDone int64) {
		t.Logf("[%3d%%] %s", percent, msg)
	}

	mkPayload := func(backupType string) contracts.BackupVMwareJobPayload {
		return contracts.BackupVMwareJobPayload{
			InstanceID: "lab", Name: vm.Name, VMMoRef: vm.MoRefID,
			StorageTargetID: "lab", RetentionDays: 1,
			ConsistencyMode: "cold", BackupType: backupType, EnableCBT: true,
		}
	}

	// 1) FULL con CBT (habilita el tracking si no está; el reconfig de una VM
	// apagada no provoca stun).
	fullRaw, err := runner.BackupVM(ctx, &creds, credsVM, mkPayload(pkgimg.BackupTypeFull), progress)
	if err != nil {
		t.Fatalf("full: %v", err)
	}
	var full contracts.VMwareBackupJobResult
	if err := json.Unmarshal(fullRaw, &full); err != nil {
		t.Fatalf("resultado del full ilegible: %v", err)
	}
	if full.BackupType != pkgimg.BackupTypeFull {
		t.Fatalf("backup_type del primero: %q", full.BackupType)
	}
	if full.CBTFallback != "" {
		t.Skipf("el host del lab no da CBT (%s): sin él no hay cadena que validar", full.CBTFallback)
	}

	// El full sellado debe llevar ChangeIds (base del incremental).
	dest, err := newUploadDest(ctx, &creds, "vm", vm.Name, time.Now().UTC().Format(dateFormat), 0)
	if err != nil {
		t.Fatalf("destino: %v", err)
	}
	raw, err := dest.getManifest(ctx, full.ManifestKey)
	if err != nil {
		t.Fatalf("leer el manifiesto del full: %v", err)
	}
	m, err := pkgimg.UnManifestForRestore(raw)
	if err != nil {
		t.Fatalf("manifiesto del full inválido: %v", err)
	}
	if len(m.VMware.ChangeIDs) == 0 {
		t.Fatal("el full no guardó ChangeIds: el siguiente incremental sería imposible")
	}

	// 2) INCREMENTAL sobre el full.
	incPayload := mkPayload(pkgimg.BackupTypeIncremental)
	incPayload.ParentManifestID = full.ManifestID
	incPayload.ParentManifestKey = full.ManifestKey
	incPayload.BaseManifestID = full.ManifestID
	incPayload.BaseManifestKey = full.ManifestKey
	incRaw, err := runner.BackupVM(ctx, &creds, credsVM, incPayload, progress)
	if err != nil {
		t.Fatalf("incremental: %v", err)
	}
	var inc contracts.VMwareBackupJobResult
	if err := json.Unmarshal(incRaw, &inc); err != nil {
		t.Fatalf("resultado del incremental ilegible: %v", err)
	}
	switch {
	case inc.BackupType == pkgimg.BackupTypeIncremental:
		if inc.Sequence != 1 {
			t.Fatalf("sequence del incremental: %d", inc.Sequence)
		}
		if inc.ParentManifestID != full.ManifestID {
			t.Fatalf("parent_manifest_id: %q ≠ %q", inc.ParentManifestID, full.ManifestID)
		}
		// El incremental sellado pasa la validación v2 completa.
		rawInc, gerr := dest.getManifest(ctx, inc.ManifestKey)
		if gerr != nil {
			t.Fatalf("leer el manifiesto incremental: %v", gerr)
		}
		mi, uerr := pkgimg.UnManifestForRestore(rawInc)
		if uerr != nil {
			t.Fatalf("manifiesto incremental inválido: %v", uerr)
		}
		if err := mi.VerifyStructure(); err != nil {
			t.Fatalf("VerifyStructure del incremental: %v", err)
		}
		if len(mi.ChangedRanges) == 0 && inc.ChangedBytes == 0 {
			t.Logf("incremental sin cambios: hereda todos los segmentos del padre (válido)")
		} else {
			t.Logf("incremental con %d rangos nuevos (%s subidos)",
				len(mi.ChangedRanges), humanBytes(inc.ChangedBytes))
		}
	case inc.CBTFallback != "":
		t.Logf("incremental degradado a full (declarado): %s", inc.CBTFallback)
	default:
		t.Fatalf("el incremental no se selló como tal ni declaró fallback: %+v", inc)
	}
}
