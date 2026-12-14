// Runner del proveedor VMware (ESXi standalone y vCenter). A diferencia de
// Proxmox, NO requiere ejecutarse en el hipervisor: corre en cualquier
// agente con conectividad HTTPS hacia ESXi/vCenter (server Linux/Windows o
// VM de backup). Las credenciales NO llegan en el payload del job: las
// entrega el plano de control por mTLS en tiempo de ejecución.
//
// Fase 1: VMWARE_TEST (conexión, TLS y detección de tipo).
// Fases siguientes: VMWARE_INVENTORY, BACKUP_VMWARE, RESTORE_VMWARE.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

// VMwareRunner ejecuta los jobs del proveedor VMware.
type VMwareRunner struct {
	DataDir string
	Log     *logging.Logger
	// AgentID es la identidad del agente; se sella en el manifiesto
	// (agent_id) en las fases de captura.
	AgentID string
}

// NewVMwareRunner crea el runner VMware.
func NewVMwareRunner(dataDir string, log *logging.Logger) *VMwareRunner {
	return &VMwareRunner{DataDir: dataDir, Log: log}
}

// vmwareConfigFrom convierte las credenciales efímeras entregadas por el
// plano de control en la configuración del cliente vSphere.
func vmwareConfigFrom(creds *contracts.VMwareCredentials) vmware.Config {
	return vmware.Config{
		URL:       creds.URL,
		Username:  creds.Username,
		Password:  creds.Password,
		VerifyTLS: creds.VerifyTLS,
		CAPEM:     creds.CAPEM,
		Type:      creds.Type,
	}
}

// toCodeError traduce un error del paquete vmware al CodeError del catálogo.
func toCodeError(err error) error {
	if err == nil {
		return nil
	}
	var ve *vmware.Error
	if errors.As(err, &ve) && ve.Code != "" {
		return &CodeError{Code: ve.Code, Message: ve.Error()}
	}
	return err
}

// Test ejecuta el job VMWARE_TEST: valida conexión, TLS y detecta el tipo
// de instancia (esxi | vcenter) con su versión. Sin operaciones sobre VMs.
func (r *VMwareRunner) Test(ctx context.Context, creds *contracts.VMwareCredentials,
	payload contracts.VMwareTestJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if creds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	start := time.Now()
	progress(10, "conectando con "+vmware.SanitizeURL(creds.URL), 0)

	c, err := vmware.NewClient(vmwareConfigFrom(creds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		// La sesión se cierra siempre: cero sesiones colgadas en hostd.
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión vSphere", "error", cerr.Error())
		}
	}()

	progress(50, "validando sesión y versión de la API", 0)
	info, err := c.TestConnection(ctx)
	if err != nil {
		return nil, toCodeError(err)
	}
	progress(100, "conexión verificada ("+info.Type+" "+info.Version+")", 0)

	result := contracts.VMwareTestJobResult{
		Type:         info.Type,
		Name:         info.Name,
		Version:      info.Version,
		APIVersion:   info.APIVersion,
		InstanceUUID: info.InstanceUUID,
		DurationSec:  time.Since(start).Seconds(),
	}
	r.Log.Info("VMWARE_TEST ok",
		"instance", payload.InstanceID,
		"endpoint", vmware.SanitizeURL(creds.URL),
		"type", info.Type, "version", info.Version)
	return json.Marshal(result)
}
