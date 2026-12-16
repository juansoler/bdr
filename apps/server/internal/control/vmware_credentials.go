// Entrega de credenciales efímeras de instancias VMware al agente, vinculada
// al job activo. Reglas de seguridad:
//   - Solo el agente autenticado (API key / mTLS) dueño del job puede pedir
//     credenciales: nunca se acepta un instance_id arbitrario.
//   - El job debe ser del proveedor VMware y estar leased/running.
//   - El rol (source|target) debe corresponder al payload del job: source es
//     la instancia del trabajo; target solo aplica al restore (puede ser otra
//     instancia para recuperación ante desastres).
//   - La contraseña se descifra solo para componer la respuesta (TLS+mTLS) y
//     expira; nunca se persiste ni se registra en logs.
package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

const vmwareCredentialsTTL = time.Hour

func (s *Server) agentVMwareCredentials(w http.ResponseWriter, r *http.Request, agent store.Agent, jobID string) {
	role := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("role")))
	if role == "" {
		role = contracts.VMwareRoleSource
	}
	if role != contracts.VMwareRoleSource && role != contracts.VMwareRoleTarget {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "role debe ser source o target")
		return
	}

	var (
		instance    *store.VMwareInstance
		errAbortMsg string
	)
	verr := s.Store.View(r.Context(), func(st *store.State) error {
		j := st.Jobs[jobID]
		if j == nil || j.AgentID != agent.ID {
			return store.ErrNotFound
		}
		if !contracts.IsVMwareJob(j.Type) &&
			j.Type != contracts.JobTypeMigratePVEToVMware &&
			j.Type != contracts.JobTypeMigrateVMwareToPVESend &&
			j.Type != contracts.JobTypeMigratePhysicalToVMware {
			errAbortMsg = "el job no pertenece al proveedor VMware"
			return fmt.Errorf("%s", errAbortMsg)
		}
		if j.State != store.JobLeased && j.State != store.JobRunning {
			errAbortMsg = "el job no está en ejecución"
			return store.ErrConflict
		}
		// Instancia pedida según el rol, validada contra el payload del job.
		var vp struct {
			InstanceID       string `json:"instance_id"`
			TargetInstanceID string `json:"target_instance_id"`
		}
		if len(j.Payload) > 0 {
			if err := json.Unmarshal(j.Payload, &vp); err != nil {
				errAbortMsg = "payload del job no interpretable"
				return fmt.Errorf("%s", errAbortMsg)
			}
		}
		want := vp.InstanceID
		if j.Type == contracts.JobTypeMigratePVEToVMware || j.Type == contracts.JobTypeMigratePhysicalToVMware {
			// En migraciones hacia VMware, instance_id es el origen: solo
			// existe credencial VMware para role=target.
			if role != contracts.VMwareRoleTarget {
				errAbortMsg = "el job de migración hacia VMware solo entrega credenciales con role=target"
				return fmt.Errorf("%s", errAbortMsg)
			}
			want = vp.TargetInstanceID
		} else if role == contracts.VMwareRoleTarget {
			// Solo el restore usa un destino distinto del origen.
			if j.Type != contracts.JobTypeVMwareRestore {
				errAbortMsg = "el rol target solo aplica al restore VMware"
				return fmt.Errorf("%s", errAbortMsg)
			}
			want = vp.TargetInstanceID
		}
		if want == "" {
			errAbortMsg = "el job no indica la instancia para el rol pedido"
			return fmt.Errorf("%s", errAbortMsg)
		}
		p := st.VMware[want]
		if p == nil {
			errAbortMsg = "la instancia del job ya no existe"
			return store.ErrNotFound
		}
		instance = p
		return nil
	})
	if verr != nil {
		switch {
		case verr == store.ErrNotFound && errAbortMsg == "":
			s.problem(w, r, http.StatusNotFound, "E_JOB_NOT_FOUND", "Job no encontrado para este agente")
		case verr == store.ErrConflict:
			s.problem(w, r, http.StatusConflict, "E_JOB_STATE", "El job no está en un estado válido")
		case verr == store.ErrNotFound:
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", errAbortMsg)
		default:
			s.problem(w, r, http.StatusForbidden, "E_FORBIDDEN", errAbortMsg)
		}
		return
	}
	if s.Box == nil {
		s.problem(w, r, http.StatusServiceUnavailable, "E_SECRETS_UNCONFIGURED",
			"Sin caja de secretos no se pueden descifrar credenciales de VMware")
		return
	}
	password, oerr := s.Box.Open(instance.PasswordEnc)
	if oerr != nil {
		s.problem(w, r, http.StatusInternalServerError, "E_SECRETS",
			"No se pudo descifrar la contraseña de la instancia VMware")
		return
	}
	now := s.Now().UTC()
	writeJSON(w, http.StatusOK, contracts.VMwareCredentials{
		InstanceID: instance.ID,
		Name:       instance.Name,
		Type:       instance.Type,
		URL:        instance.URL,
		Username:   instance.Username,
		Password:   password,
		VerifyTLS:  instance.VerifyTLS,
		CAPEM:      instance.CAPEM,
		IssuedAt:   now,
		ExpiresAt:  now.Add(vmwareCredentialsTTL),
	})
}
