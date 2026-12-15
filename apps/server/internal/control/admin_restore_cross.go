// Restauración cross-hipervisor unificada (fase C2): POST
// /api/v1/admin/restore/cross. El servidor lee el manifiesto del punto en el
// destino de almacenamiento, identifica el proveedor de origen, valida la
// combinación origen→destino y despacha el job (RESTORE_VMWARE o RESTORE_VM)
// con la topología sintetizada. Las advertencias de compatibilidad viajan en
// la respuesta para que el asistente las muestre, y el job las repite en su
// resultado. El in_place entre proveedores no existe: siempre VM nueva.
package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

func (s *Server) handleRestoreCross(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.RestoreCrossRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if req.RestorePointID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "restore_point_id es obligatorio")
		return
	}
	targetType := strings.ToLower(strings.TrimSpace(req.TargetType))
	switch targetType {
	case "vmware", "pve":
	default:
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_type debe ser \"vmware\" o \"pve\"")
		return
	}
	if req.TargetInstanceID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_instance_id es obligatorio (instancia VMware o PVE destino)")
		return
	}

	// Proveedor de origen: se determina leyendo el manifiesto del punto.
	var sourceProvider string
	var jobID string
	var warnings []string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		rp := st.RestorePoints[req.RestorePointID]
		if rp == nil || rp.SnapshotID == "" {
			return fmt.Errorf("punto de restauración no encontrado")
		}
		if rp.Kind == "lxc" {
			return fmt.Errorf("los contenedores LXC no se restauran cross-hipervisor (vzdump no es contenido raw de disco)")
		}
		targetID := rp.TargetID
		if req.StorageTargetID != "" {
			targetID = req.StorageTargetID
		}
		if targetID == "" {
			return fmt.Errorf("el punto no tiene destino de almacenamiento asociado")
		}
		target := st.Storage[targetID]
		if target == nil {
			return fmt.Errorf("el destino de almacenamiento del punto (%s) no existe", targetID)
		}
		mb, rerr := s.readTargetObject(r.Context(), target, rp.SnapshotID)
		if rerr != nil {
			return fmt.Errorf("no se pudo leer el manifiesto del punto: %v", rerr)
		}
		m, perr := pkgimg.UnManifestForRestore(mb)
		if perr != nil {
			return fmt.Errorf("el manifiesto del punto es inválido: %v", perr)
		}
		switch {
		case m.SchemaVersion == pkgimg.SchemaVersionV2 && m.Provider == pkgimg.ProviderVMware:
			sourceProvider = "vmware"
		case m.Kind == "vm" && m.VM != nil:
			sourceProvider = "pve"
		case m.Kind == "image":
			sourceProvider = "physical"
		default:
			return fmt.Errorf("el punto (%s, schema %d) no es restaurable cross-hipervisor", m.Kind, m.SchemaVersion)
		}
		if sourceProvider == targetType {
			// Mismo proveedor: el flujo normal (in_place/new) es mejor opción.
			return fmt.Errorf("el punto ya es de %s: usa el asistente de restauración propio (in_place o nueva VM)", targetType)
		}

		// Advertencias de compatibilidad (el asistente las muestra y el job
		// las repite en su resultado).
		warnings = crossRestoreWarnings(m, targetType, req)

		now := s.Now().UTC()
		switch targetType {
		case "pve":
			p, agent, aerr := s.pveInstanceAgent(st, req.TargetInstanceID)
			if aerr != nil {
				if aerr == store.ErrNotFound {
					return fmt.Errorf("la instancia PVE destino no existe")
				}
				return aerr
			}
			if strings.TrimSpace(req.TargetStorage) == "" {
				return fmt.Errorf("target_storage es obligatorio para restaurar en Proxmox (elige el storage/volumen destino)")
			}
			if strings.ToLower(strings.TrimSpace(req.DiskBus)) == "" {
				return fmt.Errorf("disk_bus es obligatorio (sata | scsi | virtio): el asistente pregunta la controladora")
			}
			payload, _ := json.Marshal(contracts.RestoreVMJobPayload{
				InstanceID: p.ID, Node: req.Node,
				ManifestKey: rp.SnapshotID, StorageTargetID: targetID,
				Mode: "new", TargetVMID: req.TargetVMID,
				TargetName: req.TargetName, TargetStorage: req.TargetStorage,
				Verify:            req.Verify,
				Cores:             req.Cores,
				MemoryMiB:         req.MemoryMiB,
				DiskBus:           strings.ToLower(strings.TrimSpace(req.DiskBus)),
				NetBridge:         req.NetBridge,
				NetModel:          strings.ToLower(strings.TrimSpace(req.NetModel)),
				NetLinkDown:       boolPtr(!req.ConnectNICsOnBoot),
				Firmware:          strings.ToLower(strings.TrimSpace(req.Firmware)),
				TPM:               req.TPM,
				SecureBoot:        req.SecureBoot,
				StartAfterRestore: req.StartAfterRestore,
			})
			jid, _ := newID()
			st.Jobs[jid] = &store.Job{
				ID: jid, Type: contracts.JobTypeRestoreVM, State: store.JobPending,
				AgentID: agent.ID, Trigger: "manual",
				Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
				CreatedAt: now, UpdatedAt: now,
			}
			st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
			jobID = jid
		case "vmware":
			p := st.VMware[req.TargetInstanceID]
			if p == nil {
				return fmt.Errorf("la instancia VMware destino no existe")
			}
			if p.AgentID == "" {
				return fmt.Errorf("la instancia VMware destino no tiene un agente vinculado")
			}
			agent := st.Agents[p.AgentID]
			if agent == nil || agent.RevokedAt != nil {
				return fmt.Errorf("el agente vinculado a la instancia destino no existe o está revocado")
			}
			if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
				return fmt.Errorf("el agente %s no soporta VMware", agent.Hostname)
			}
			if strings.TrimSpace(req.TargetDatastore) == "" {
				return fmt.Errorf("target_datastore es obligatorio para restaurar en VMware (elige el datastore destino)")
			}
			if strings.TrimSpace(req.DiskController) == "" {
				return fmt.Errorf("disk_controller es obligatorio (lsilogicsas | pvscsi | sata): el asistente pregunta la controladora")
			}
			firmware := strings.ToLower(strings.TrimSpace(req.Firmware))
			if firmware == "uefi" {
				firmware = "efi" // alias del asistente
			}
			switch firmware {
			case "", "efi", "bios":
			default:
				return fmt.Errorf("firmware inválido: %q (efi | bios)", req.Firmware)
			}
			if req.TPM != nil && *req.TPM && firmware == "bios" {
				return fmt.Errorf("el vTPM exige firmware EFI: elige UEFI en el asistente o desmarca el vTPM")
			}
			payload, _ := json.Marshal(contracts.RestoreVMwareJobPayload{
				// InstanceID = instancia destino: el agente pide sus
				// credenciales (rol source) y restoreNew las usa como
				// destino al no haber TargetInstanceID.
				InstanceID:         p.ID,
				ManifestKey:        rp.SnapshotID,
				StorageTargetID:    targetID,
				Mode:               "new",
				TargetDatastore:    req.TargetDatastore,
				TargetHost:         req.TargetHost,
				TargetPool:         req.TargetPool,
				TargetDatacenter:   req.TargetDatacenter,
				TargetName:         req.TargetName,
				DiskController:     strings.ToLower(strings.TrimSpace(req.DiskController)),
				Firmware:           firmware,
				Network:            req.Network,
				Cores:              req.Cores,
				MemoryMiB:          req.MemoryMiB,
				TPM:                req.TPM,
				ConnectNICsOnBoot:  req.ConnectNICsOnBoot,
				VerifyAfterRestore: req.Verify != nil && *req.Verify,
				StartAfterRestore:  req.StartAfterRestore,
			})
			jid, _ := newID()
			st.Jobs[jid] = &store.Job{
				ID: jid, Type: contracts.JobTypeVMwareRestore, State: store.JobPending,
				AgentID: agent.ID, Trigger: "manual",
				Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
				CreatedAt: now, UpdatedAt: now,
			}
			st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
			jobID = jid
		}
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	s.audit(r, a, "restore.cross", "restore_point", req.RestorePointID, "ok",
		map[string]string{"target": targetType, "instance": req.TargetInstanceID, "job": jobID})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{
		JobID: jobID, State: store.JobPending,
		Warnings: warnings,
	})
}

// crossRestoreWarnings genera las advertencias de compatibilidad del
// restore cross según el origen, el destino y las opciones del operador.
// El asistente las muestra en la confirmación; nunca bloquean.
func crossRestoreWarnings(m *pkgimg.Manifest, targetType string, req contracts.RestoreCrossRequest) []string {
	var out []string
	isWindows := strings.Contains(strings.ToLower(m.Host.OSFamily), "windows")
	if m.SchemaVersion == pkgimg.SchemaVersionV2 && m.Provider == pkgimg.ProviderVMware {
		isWindows = strings.EqualFold(m.Host.OSFamily, "windowsGuest")
	}

	if isWindows {
		if targetType == "pve" {
			bus := strings.ToLower(strings.TrimSpace(req.DiskBus))
			if bus == "scsi" || bus == "virtio" {
				out = append(out, "Windows restaurado en Proxmox con "+bus+
					" puede no arrancar sin drivers VirtIO: instala los drivers o elige SATA en el asistente")
			}
			model := strings.ToLower(strings.TrimSpace(req.NetModel))
			if model == "virtio" {
				out = append(out, "La NIC VirtIO puede no tener driver en el Windows origen: e1000 es la opción segura")
			}
		}
		out = append(out, "La activación de Windows puede pedir re-activación al cambiar el hardware virtual")
	}
	if targetType == "vmware" {
		if strings.EqualFold(strings.TrimSpace(req.DiskController), "pvscsi") && isWindows {
			out = append(out, "La controladora Paravirtual (pvscsi) puede no arrancar Windows sin drivers VMware Tools: LSI Logic SAS es la opción segura")
		}
		if req.TPM != nil && *req.TPM {
			out = append(out, "El vTPM se crea VACÍO: el estado criptográfico del origen no migra y BitLocker puede pedir la clave de recuperación; además el host necesita un key provider local")
		}
		out = append(out, "Las MAC de las NICs son nuevas y las NICs nacen desconectadas para evitar conflictos de IP con la VM original")
	}
	if targetType == "pve" {
		firmware := strings.ToLower(strings.TrimSpace(req.Firmware))
		if firmware == "" && m.SchemaVersion == pkgimg.SchemaVersionV2 {
			firmware = strings.ToLower(m.VMware.Firmware)
		}
		if firmware == "efi" || strings.EqualFold(m.Security.BootMode, "uefi") {
			out = append(out, "El efidisk0 (NVRAM UEFI) se crea nuevo: en el primer arranque elige el dispositivo de arranque en el menú de OVMF si no arranca directo")
		}
		if m.SchemaVersion == pkgimg.SchemaVersionV2 && m.VMware != nil && m.VMware.TPM {
			out = append(out, "La VM origen tiene vTPM: si activas el vTPM en Proxmox, BitLocker puede pedir la clave de recuperación (el estado del TPM no migra)")
		}
		if m.SchemaVersion == pkgimg.SchemaVersionV2 && m.VMware != nil {
			var rdm []string
			for _, d := range m.VMware.Disks {
				if !d.Supported && d.IsRDM {
					rdm = append(rdm, d.Label)
				}
			}
			if len(rdm) > 0 {
				out = append(out, "Discos RDM/raw NO incluidos en el backup (excluidos en la captura): "+strings.Join(rdm, ", "))
			}
		}
		out = append(out, "Las NICs nacen desconectadas (link_down) para evitar conflictos de IP con la VM original en VMware")
	}
	return out
}

func boolPtr(v bool) *bool { return &v }
