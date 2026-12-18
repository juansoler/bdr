// Package jobs ejecuta los trabajos que recibe el agente.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/integrity"
	"github.com/juansoler/bdr/packages/logging"
)

// CodeError asocia un error a un código del catálogo de la API.
type CodeError struct {
	Code    string
	Message string
	// CleanupPrefix es el prefijo de claves del destino donde el backup
	// quedó a medias (solo en fallos posteriores a crear el destino): el
	// agente lo reporta en el resultado del job fallido y el panel ofrece
	// limpiar esos objetos en vez de acumularlos.
	CleanupPrefix string
}

func (e *CodeError) Error() string { return e.Message }

// FailureResult serializa el resultado de un fallo de backup: el prefijo de
// destino donde quedaron los objetos a medias, para que el panel ofrezca
// limpiarlos. nil si no aplica (fallos previos a crear el destino).
func FailureResult(err error) json.RawMessage {
	ce, ok := err.(*CodeError)
	if !ok || ce == nil || ce.CleanupPrefix == "" {
		return nil
	}
	out, jerr := json.Marshal(map[string]any{"dest_prefix": ce.CleanupPrefix})
	if jerr != nil {
		return nil
	}
	return out
}

// ErrorCode devuelve el código de un CodeError o E_JOB_FAILED.
func ErrorCode(err error) string {
	var ce *CodeError
	if errors.As(err, &ce) && ce.Code != "" {
		return ce.Code
	}
	return "E_JOB_FAILED"
}

// SnapshotRequest describe una captura de una ruta.
type SnapshotRequest struct {
	Path        string
	JobID       string
	PlanID      string
	Excludes    []string
	Retention   *contracts.Retention
	Credentials *contracts.RepositoryCredentials
}

// SnapshotResult es el resultado de una captura.
type SnapshotResult struct {
	Summary      contracts.SnapshotSummary
	KopiaVersion string
	Raw          json.RawMessage `json:"raw,omitempty"`
}

// RestoreSpec describe una restauración de Kopia.
type RestoreSpec struct {
	Source      string // id de snapshot o id/elemento
	Destination string
	Overwrite   bool
	Credentials *contracts.RepositoryCredentials
}

// RestoreResult es el resultado medido de una restauración.
type RestoreResult struct {
	Files        int64
	Dirs         int64
	Bytes        int64
	KopiaVersion string
}

// VerifyRestoreSpec configura la verificación bit a bit tras restaurar.
type VerifyRestoreSpec struct {
	Source           string // RootObjectID o SnapshotID
	ManifestObjectID string
	Items            []string
	Destination      string
	Credentials      *contracts.RepositoryCredentials
}

// RestoreVerifier es implementado por runners capaces de releer el destino
// restaurado y verificar su SHA-256 bit a bit contra el snapshot/manifiesto.
type RestoreVerifier interface {
	VerifyRestored(ctx context.Context, spec VerifyRestoreSpec) (*integrity.VerifyReport, error)
}

// Runner abstrae el motor de backup (Kopia en producción, fake en tests).
type Runner interface {
	Snapshot(ctx context.Context, req SnapshotRequest) (SnapshotResult, error)
	Restore(ctx context.Context, spec RestoreSpec) (RestoreResult, error)
	Version(ctx context.Context) string
}

// Progress es una actualización de progreso de un job.
type Progress struct {
	Percent    int
	Message    string
	BytesDone  int64
	BytesTotal int64
}

// MigrateStreamClient abstrae el cliente de relay del agente para
// migraciones directas Proxmox → Proxmox.
type MigrateStreamClient interface {
	PushMigrateStream(ctx context.Context, sessionID string, body io.Reader) error
	PullMigrateStream(ctx context.Context, sessionID string) (io.ReadCloser, error)
}

// RunOptions reúne las dependencias de una ejecución de job.
type RunOptions struct {
	Credentials *contracts.RepositoryCredentials
	// VMware: credenciales efímeras de la instancia VMware origen que el
	// agente obtiene del plano de control (solo jobs del proveedor VMware).
	// VMwareTarget: credenciales del destino (restore cross-vCenter, fase 10,
	// y migración directa Proxmox → VMware).
	VMware        *contracts.VMwareCredentials
	VMwareTarget  *contracts.VMwareCredentials
	MigrateStream MigrateStreamClient
	Progress      func(Progress)
	Log           func(level, message string)
}

// Executor ejecuta jobs BACKUP_FILE y RESTORE_FILE.
type Executor struct {
	Runner Runner
	Log    *logging.Logger

	imageRunner ImageCapturer
	vmRunner    VMOperator
	lxcRunner   LXOperator
	sqlRunner   SQLRunner
	pgRunner    PGRunner
	// vmwareRunner: proveedor VMware (opcional).
	vmwareRunner VMwareOperator
	// vmMigrator: migración directa de VMs Proxmox (opcional; por defecto
	// si vmRunner implementa VMMigrator se usa automáticamente).
	vmMigrator VMMigrator
	// pveHostOp: backup/restore de configuración de nodo PVE y migración LXC.
	pveHostOp PVEHostOperator
}

// PVEHostOperator ejecuta backup/restore de configuración de nodo PVE y
// migración directa de contenedores LXC.
type PVEHostOperator interface {
	BackupPVEHost(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.BackupPVEHostJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	RestorePVEHost(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.RestorePVEHostJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigratePVEHostSend(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigratePVEHostSendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigratePVEHostRecv(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigratePVEHostRecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigrateLXCSend(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigrateLXCSendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigrateLXCRecv(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigrateLXCRecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

func (e *Executor) pveHostOperator() PVEHostOperator {
	if e.pveHostOp != nil {
		return e.pveHostOp
	}
	if op, ok := e.vmRunner.(PVEHostOperator); ok {
		return op
	}
	return nil
}

// VMMigrator ejecuta migraciones directas de VMs Proxmox sin storage de backup.
type VMMigrator interface {
	MigratePVEToVMware(ctx context.Context, vmTarget *contracts.VMwareCredentials,
		payload contracts.MigratePVEToVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigratePVESend(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigratePVESendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigratePVERecv(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigratePVERecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetVMMigrator inyecta el ejecutor de migraciones Proxmox.
func (e *Executor) SetVMMigrator(m VMMigrator) { e.vmMigrator = m }

func (e *Executor) migrator() VMMigrator {
	if e.vmMigrator != nil {
		return e.vmMigrator
	}
	if m, ok := e.vmRunner.(VMMigrator); ok {
		return m
	}
	return nil
}

// NewExecutor crea un ejecutor.
func NewExecutor(r Runner, log *logging.Logger) *Executor {
	return &Executor{Runner: r, Log: log}
}

// Execute procesa un job y devuelve el resultado JSON.
func (e *Executor) Execute(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.Runner == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "runner no configurado"}
	}
	switch job.Type {
	case contracts.JobTypeBackupFile:
		return e.executeBackup(ctx, job, opts)
	case contracts.JobTypeRestoreFile:
		return e.executeRestore(ctx, job, opts)
	case contracts.JobTypeBackupImage:
		return e.executeBackupImage(ctx, job, opts)
	case contracts.JobTypeBackupVM:
		return e.executeBackupVM(ctx, job, opts)
	case contracts.JobTypeRestoreVM:
		return e.executeRestoreVM(ctx, job, opts)
	case contracts.JobTypeMigratePVEToVMware:
		return e.executeMigratePVEToVMware(ctx, job, opts)
	case contracts.JobTypeMigratePVESend:
		return e.executeMigratePVESend(ctx, job, opts)
	case contracts.JobTypeMigratePVERecv:
		return e.executeMigratePVERecv(ctx, job, opts)
	case contracts.JobTypeMigrateVMwareToPVESend:
		return e.executeMigrateVMwareToPVESend(ctx, job, opts)
	case contracts.JobTypeMigratePhysicalToPVESend:
		return e.executeMigratePhysicalToPVESend(ctx, job, opts)
	case contracts.JobTypeMigratePhysicalToVMware:
		return e.executeMigratePhysicalToVMware(ctx, job, opts)
	case contracts.JobTypeVMwareTest:
		return e.executeVMwareTest(ctx, job, opts)
	case contracts.JobTypeVMwareInventory:
		return e.executeVMwareInventory(ctx, job, opts)
	case contracts.JobTypeVMwareBackup:
		return e.executeVMwareBackup(ctx, job, opts)
	case contracts.JobTypeVMwareRestore:
		return e.executeVMwareRestore(ctx, job, opts)
	case contracts.JobTypeBackupLXC:
		return e.executeBackupLXC(ctx, job, opts)
	case contracts.JobTypeRestoreLXC:
		return e.executeRestoreLXC(ctx, job, opts)
	case contracts.JobTypeBackupPVEHost:
		return e.executeBackupPVEHost(ctx, job, opts)
	case contracts.JobTypeRestorePVEHost:
		return e.executeRestorePVEHost(ctx, job, opts)
	case contracts.JobTypeMigratePVEHostSend:
		return e.executeMigratePVEHostSend(ctx, job, opts)
	case contracts.JobTypeMigratePVEHostRecv:
		return e.executeMigratePVEHostRecv(ctx, job, opts)
	case contracts.JobTypeMigrateLXCSend:
		return e.executeMigrateLXCSend(ctx, job, opts)
	case contracts.JobTypeMigrateLXCRecv:
		return e.executeMigrateLXCRecv(ctx, job, opts)
	case contracts.JobTypeSQLBackup:
		return e.executeSQLBackup(ctx, job, opts)
	case contracts.JobTypeSQLRestore:
		return e.executeSQLRestore(ctx, job, opts)
	case contracts.JobTypeSQLVerify:
		return e.executeSQLVerify(ctx, job, opts)
	case contracts.JobTypeSQLInventory:
		return e.executeSQLInventory(ctx, job, opts)
	case contracts.JobTypeSQLDiscover:
		return e.executeSQLDiscover(ctx, job)
	case contracts.JobTypePGDiscover:
		return e.executePGDiscover(ctx, job)
	case contracts.JobTypeSQLCheckDB:
		return e.executeSQLCheckDB(ctx, job, opts)
	case contracts.JobTypeSQLCertBackup:
		return e.executeSQLCertBackup(ctx, job, opts)
	case contracts.JobTypePGDump:
		return e.executePGDump(ctx, job, opts)
	case contracts.JobTypePGRestore:
		return e.executePGRestore(ctx, job, opts)
	case contracts.JobTypePGVerify:
		return e.executePGVerify(ctx, job, opts)
	case contracts.JobTypePGInventory:
		return e.executePGInventory(ctx, job, opts)
	default:
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "tipo de job no soportado: " + job.Type}
	}
}

// ImageCapturer captura imágenes completas de disco (BACKUP_IMAGE); opcional
// para que los tests y agentes antiguos sin soporte sigan funcionando.
type ImageCapturer interface {
	Capture(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.ImageJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetImageRunner inyecta el runner de imágenes.
func (e *Executor) SetImageRunner(r ImageCapturer) { e.imageRunner = r }

// PhysicalMigrator ejecuta migraciones P2V directas desde un equipo físico
// hacia Proxmox o VMware sin pasar por el storage de backup.
type PhysicalMigrator interface {
	MigrateToPVESend(ctx context.Context, stream MigrateStreamClient,
		payload contracts.MigratePhysicalToPVESendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	MigrateToVMware(ctx context.Context, vmTarget *contracts.VMwareCredentials,
		payload contracts.MigratePhysicalToVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// VMOperator ejecuta backup/restore de VMs de Proxmox en el nodo PVE.
type VMOperator interface {
	BackupVM(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.BackupVMJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	RestoreVM(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.RestoreVMJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetVMRunner inyecta el runner de VMs.
func (e *Executor) SetVMRunner(r VMOperator) { e.vmRunner = r }

// VMwareOperator ejecuta los jobs del proveedor VMware (ESXi/vCenter vía
// govmomi). Opcional: agentes antiguos sin el proveedor responden E_JOB_TYPE,
// igual que el resto de runners. Las credenciales de la instancia viajan en
// opts.VMware (entregadas por el plano de control en tiempo de ejecución).
type VMwareOperator interface {
	Test(ctx context.Context, creds *contracts.VMwareCredentials,
		payload contracts.VMwareTestJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Inventory(ctx context.Context, creds *contracts.VMwareCredentials,
		payload contracts.VMwareInventoryJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	BackupVM(ctx context.Context, repoCreds *contracts.RepositoryCredentials, creds *contracts.VMwareCredentials,
		payload contracts.BackupVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	RestoreVM(ctx context.Context, repoCreds *contracts.RepositoryCredentials, creds *contracts.VMwareCredentials,
		target *contracts.VMwareCredentials, payload contracts.RestoreVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetVMwareRunner inyecta el runner VMware.
func (e *Executor) SetVMwareRunner(r VMwareOperator) { e.vmwareRunner = r }

// VMwareMigrator ejecuta migraciones directas desde VMware hacia Proxmox.
type VMwareMigrator interface {
	MigrateToPVESend(ctx context.Context, creds *contracts.VMwareCredentials, stream MigrateStreamClient,
		payload contracts.MigrateVMwareToPVESendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// LXOperator ejecuta backup/restore de contenedores LXC de Proxmox en el
// nodo PVE (opcional: agentes antiguos sin soporte responden E_JOB_TYPE).
type LXOperator interface {
	BackupLXC(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.BackupLXCJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	RestoreLXC(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.RestoreLXCJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetLXCRunner inyecta el runner de contenedores LXC.
func (e *Executor) SetLXCRunner(r LXOperator) { e.lxcRunner = r }

// SQLRunner ejecuta los jobs del motor SQL Server (RF-40/A-11): backup,
// restauración, verificación e inventario sobre la instancia del host.
// Opcional: los agentes sin soporte SQL responden E_JOB_TYPE, como el resto
// de runners.
type SQLRunner interface {
	Backup(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.SQLBackupJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Restore(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.SQLRestoreJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Verify(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.SQLVerifyJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Inventory(ctx context.Context, payload contracts.SQLInventoryJobPayload) (json.RawMessage, error)
	Discover(ctx context.Context) (json.RawMessage, error)
	CheckDB(ctx context.Context, payload contracts.SQLCheckDBJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	CertBackup(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.SQLCertBackupJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
}

// SetSQLRunner inyecta el runner del motor SQL Server.
func (e *Executor) SetSQLRunner(r SQLRunner) { e.sqlRunner = r }

// PGRunner ejecuta los jobs del motor PostgreSQL (pg_dump/pg_restore).
// Opcional: agentes sin soporte responden E_JOB_TYPE.
type PGRunner interface {
	Dump(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.PGDumpJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Restore(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.PGRestoreJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Verify(ctx context.Context, creds *contracts.RepositoryCredentials,
		payload contracts.PGVerifyJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error)
	Inventory(ctx context.Context, payload contracts.PGInventoryJobPayload) (json.RawMessage, error)
	Discover(ctx context.Context) (json.RawMessage, error)
}

// SetPGRunner inyecta el runner PostgreSQL.
func (e *Executor) SetPGRunner(r PGRunner) { e.pgRunner = r }

func (e *Executor) executeBackupLXC(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.lxcRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support LXC container backup (update the agent on the PVE node)"}
	}
	var payload contracts.BackupLXCJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.lxcRunner.BackupLXC(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeRestoreLXC(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.lxcRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support LXC container restore (update the agent on the PVE node)"}
	}
	var payload contracts.RestoreLXCJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.lxcRunner.RestoreLXC(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeBackupPVEHost(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox host configuration backup"}
	}
	var payload contracts.BackupPVEHostJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	return op.BackupPVEHost(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeRestorePVEHost(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox host configuration restore"}
	}
	var payload contracts.RestorePVEHostJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	return op.RestorePVEHost(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeMigratePVEHostSend(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox host configuration migration"}
	}
	var payload contracts.MigratePVEHostSendJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	prog := func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	}
	if payload.LocalRecv != nil {
		return runGenericLocalPair(ctx, prog,
			func(lctx context.Context, st MigrateStreamClient, p func(int, string, int64)) (json.RawMessage, error) {
				return op.MigratePVEHostSend(lctx, st, payload, p)
			},
			func(lctx context.Context, st MigrateStreamClient, p func(int, string, int64)) (json.RawMessage, error) {
				return op.MigratePVEHostRecv(lctx, st, *payload.LocalRecv, p)
			},
		)
	}
	return op.MigratePVEHostSend(ctx, opts.MigrateStream, payload, prog)
}

func (e *Executor) executeMigratePVEHostRecv(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox host configuration migration"}
	}
	var payload contracts.MigratePVEHostRecvJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	return op.MigratePVEHostRecv(ctx, opts.MigrateStream, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeMigrateLXCSend(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox LXC migration"}
	}
	var payload contracts.MigrateLXCSendJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	prog := func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	}
	if payload.LocalRecv != nil {
		return runGenericLocalPair(ctx, prog,
			func(lctx context.Context, st MigrateStreamClient, p func(int, string, int64)) (json.RawMessage, error) {
				return op.MigrateLXCSend(lctx, st, payload, p)
			},
			func(lctx context.Context, st MigrateStreamClient, p func(int, string, int64)) (json.RawMessage, error) {
				return op.MigrateLXCRecv(lctx, st, *payload.LocalRecv, p)
			},
		)
	}
	return op.MigrateLXCSend(ctx, opts.MigrateStream, payload, prog)
}

func (e *Executor) executeMigrateLXCRecv(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	op := e.pveHostOperator()
	if op == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox LXC migration"}
	}
	var payload contracts.MigrateLXCRecvJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload: " + err.Error()}
	}
	return op.MigrateLXCRecv(ctx, opts.MigrateStream, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func runGenericLocalPair(
	ctx context.Context,
	prog func(int, string, int64),
	runSend func(context.Context, MigrateStreamClient, func(int, string, int64)) (json.RawMessage, error),
	runRecv func(context.Context, MigrateStreamClient, func(int, string, int64)) (json.RawMessage, error),
) (json.RawMessage, error) {
	pr, pw := io.Pipe()
	stream := &localPipeStream{pr: pr, pw: pw}
	pairCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		raw json.RawMessage
		err error
	}
	sendCh := make(chan res, 1)
	go func() {
		raw, err := runSend(pairCtx, stream, prog)
		if err != nil {
			_ = pw.CloseWithError(err)
			_ = pr.CloseWithError(err)
			cancel()
		}
		sendCh <- res{raw: raw, err: err}
	}()
	recvRaw, recvErr := runRecv(pairCtx, stream, prog)
	if recvErr != nil {
		_ = pr.CloseWithError(recvErr)
		_ = pw.CloseWithError(recvErr)
		cancel()
	}
	sres := <-sendCh
	if recvErr != nil {
		return nil, recvErr
	}
	if sres.err != nil {
		return nil, sres.err
	}
	return recvRaw, nil
}

func (e *Executor) executeMigratePVEToVMware(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m := e.migrator()
	if m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox VM migration"}
	}
	var payload contracts.MigratePVEToVMwareJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return m.MigratePVEToVMware(ctx, opts.VMwareTarget, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeMigratePVESend(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m := e.migrator()
	if m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox VM migration"}
	}
	var payload contracts.MigratePVESendJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	prog := func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	}
	if payload.LocalRecv != nil {
		return e.runLocalMigrationPair(ctx, *payload.LocalRecv, prog, func(lctx context.Context, stream MigrateStreamClient, sendProg func(int, string, int64)) (json.RawMessage, error) {
			return m.MigratePVESend(lctx, stream, payload, sendProg)
		}, m)
	}
	return m.MigratePVESend(ctx, opts.MigrateStream, payload, prog)
}

func (e *Executor) executeMigratePVERecv(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m := e.migrator()
	if m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox VM migration"}
	}
	var payload contracts.MigratePVERecvJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return m.MigratePVERecv(ctx, opts.MigrateStream, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeMigrateVMwareToPVESend(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m, ok := e.vmwareRunner.(VMwareMigrator)
	if !ok || m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support VMware-to-Proxmox migration"}
	}
	var payload contracts.MigrateVMwareToPVESendJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	prog := func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	}
	if payload.LocalRecv != nil {
		mig := e.migrator()
		if mig == nil {
			return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support Proxmox VM migration"}
		}
		return e.runLocalMigrationPair(ctx, *payload.LocalRecv, prog, func(lctx context.Context, stream MigrateStreamClient, sendProg func(int, string, int64)) (json.RawMessage, error) {
			return m.MigrateToPVESend(lctx, opts.VMware, stream, payload, sendProg)
		}, mig)
	}
	return m.MigrateToPVESend(ctx, opts.VMware, opts.MigrateStream, payload, prog)
}

type localPipeStream struct {
	pr            *io.PipeReader
	pw            *io.PipeWriter
	streamStarted atomic.Bool
}

func (p *localPipeStream) PushMigrateStream(ctx context.Context, sessionID string, body io.Reader) error {
	p.streamStarted.Store(true)
	_, err := io.Copy(p.pw, body)
	if err != nil {
		_ = p.pw.CloseWithError(err)
		return err
	}
	return p.pw.Close()
}

func (p *localPipeStream) PullMigrateStream(ctx context.Context, sessionID string) (io.ReadCloser, error) {
	return p.pr, nil
}

// runLocalMigrationPair ejecuta emisor y receptor en paralelo dentro del mismo
// agente mediante un io.Pipe en memoria (cuando origen y destino comparten agente).
func (e *Executor) runLocalMigrationPair(
	ctx context.Context,
	recvPayload contracts.MigratePVERecvJobPayload,
	prog func(int, string, int64),
	runSend func(context.Context, MigrateStreamClient, func(int, string, int64)) (json.RawMessage, error),
	mig VMMigrator,
) (json.RawMessage, error) {
	localCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	pr, pw := io.Pipe()
	pipe := &localPipeStream{pr: pr, pw: pw}

	var (
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		defer errMu.Unlock()
		if firstErr == nil || (ErrorCode(firstErr) == "E_CANCELED" && ErrorCode(err) != "E_CANCELED") {
			firstErr = err
		}
	}

	var (
		progMu      sync.Mutex
		lastSendPct int
		lastSendMsg string
	)
	sendProg := func(percent int, msg string, bytesDone int64) {
		if pipe.streamStarted.Load() {
			return
		}
		progMu.Lock()
		defer progMu.Unlock()
		if pipe.streamStarted.Load() {
			return
		}
		if percent > 4 {
			percent = 4
		}
		lastSendPct = percent
		lastSendMsg = msg
		if prog != nil {
			prog(percent, msg, bytesDone)
		}
	}
	recvProg := func(percent int, msg string, bytesDone int64) {
		progMu.Lock()
		defer progMu.Unlock()
		if !pipe.streamStarted.Load() && percent <= 1 {
			if prog != nil {
				if lastSendMsg != "" {
					prog(lastSendPct, lastSendMsg, 0)
				} else {
					prog(1, "preparing source VM for local migration", 0)
				}
			}
			return
		}
		if prog != nil {
			prog(percent, msg, bytesDone)
		}
	}

	type sendRes struct {
		err error
	}
	sendCh := make(chan sendRes, 1)
	go func() {
		_, err := runSend(localCtx, pipe, sendProg)
		if err != nil {
			recordErr(err)
			_ = pw.CloseWithError(err)
			cancel()
		} else {
			_ = pw.Close()
		}
		sendCh <- sendRes{err: err}
	}()

	recvRaw, recvErr := mig.MigratePVERecv(localCtx, pipe, recvPayload, recvProg)
	if recvErr != nil {
		recordErr(recvErr)
		_ = pr.CloseWithError(recvErr)
		cancel()
		sr := <-sendCh
		recordErr(sr.err)
		errMu.Lock()
		outErr := firstErr
		errMu.Unlock()
		return nil, outErr
	}
	sr := <-sendCh
	if sr.err != nil {
		return nil, sr.err
	}
	return recvRaw, nil
}

func (e *Executor) executeMigratePhysicalToPVESend(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m, ok := e.imageRunner.(PhysicalMigrator)
	if !ok || m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support direct physical-to-Proxmox migration"}
	}
	var payload contracts.MigratePhysicalToPVESendJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return m.MigrateToPVESend(ctx, opts.MigrateStream, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeMigratePhysicalToVMware(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	m, ok := e.imageRunner.(PhysicalMigrator)
	if !ok || m == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE", Message: "this agent does not support direct physical-to-VMware migration"}
	}
	var payload contracts.MigratePhysicalToVMwareJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return m.MigrateToVMware(ctx, opts.VMwareTarget, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeSQLBackup(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLBackupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.Backup(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeSQLRestore(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLRestoreJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.Restore(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeSQLVerify(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLVerifyJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.Verify(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeSQLInventory(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLInventoryJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.Inventory(ctx, payload)
}

func (e *Executor) executeSQLDiscover(ctx context.Context, job contracts.JobView) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	return e.sqlRunner.Discover(ctx)
}

func (e *Executor) executePGDiscover(ctx context.Context, job contracts.JobView) (json.RawMessage, error) {
	if e.pgRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the PostgreSQL engine (update the agent, version >= 0.16.20)"}
	}
	return e.pgRunner.Discover(ctx)
}

func (e *Executor) executeSQLCheckDB(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLCheckDBJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.CheckDB(ctx, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeSQLCertBackup(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.sqlRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the SQL Server engine (install the agent on the SQL host, version >= 0.14.0)"}
	}
	var payload contracts.SQLCertBackupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.sqlRunner.CertBackup(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executePGDump(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.pgRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the PostgreSQL engine (update the agent, version >= 0.16.20)"}
	}
	var payload contracts.PGDumpJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.pgRunner.Dump(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executePGRestore(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.pgRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the PostgreSQL engine (update the agent, version >= 0.16.20)"}
	}
	var payload contracts.PGRestoreJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.pgRunner.Restore(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executePGVerify(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.pgRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the PostgreSQL engine (update the agent, version >= 0.16.20)"}
	}
	var payload contracts.PGVerifyJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.pgRunner.Verify(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executePGInventory(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.pgRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support the PostgreSQL engine (update the agent, version >= 0.16.20)"}
	}
	var payload contracts.PGInventoryJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.pgRunner.Inventory(ctx, payload)
}

// executeVMwareTest ejecuta el job VMWARE_TEST del proveedor VMware.
func (e *Executor) executeVMwareTest(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmwareRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VMware jobs (update the agent, version >= 0.24.0)"}
	}
	var payload contracts.VMwareTestJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	if opts.VMware == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	return e.vmwareRunner.Test(ctx, opts.VMware, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

// executeVMwareInventory ejecuta el job VMWARE_INVENTORY del proveedor VMware.
func (e *Executor) executeVMwareInventory(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmwareRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VMware jobs (update the agent, version >= 0.24.0)"}
	}
	var payload contracts.VMwareInventoryJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	if opts.VMware == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	return e.vmwareRunner.Inventory(ctx, opts.VMware, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

// executeVMwareBackup ejecuta el job BACKUP_VMWARE del proveedor VMware
// (fase 4: VM apagada; fase 5 añade encendidas con snapshot).
func (e *Executor) executeVMwareBackup(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmwareRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VMware jobs (update the agent, version >= 0.24.0)"}
	}
	var payload contracts.BackupVMwareJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	if opts.VMware == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	return e.vmwareRunner.BackupVM(ctx, opts.Credentials, opts.VMware, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

// executeVMwareRestore ejecuta el job RESTORE_VMWARE del proveedor VMware
// (fase 6: new; fase 7 añade in_place). Las credenciales source y target
// llegan por el canal de credenciales del job (roles source|target).
func (e *Executor) executeVMwareRestore(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmwareRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VMware jobs (update the agent, version >= 0.24.0)"}
	}
	var payload contracts.RestoreVMwareJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	if opts.VMware == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials (source) for this job"}
	}
	return e.vmwareRunner.RestoreVM(ctx, opts.Credentials, opts.VMware, opts.VMwareTarget, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeBackupVM(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VM backup (install it on the PVE node with agent >= 0.7.0)"}
	}
	var payload contracts.BackupVMJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.vmRunner.BackupVM(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeRestoreVM(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.vmRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support VM restore (install it on the PVE node with agent >= 0.7.0)"}
	}
	var payload contracts.RestoreVMJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.vmRunner.RestoreVM(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeBackupImage(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	if e.imageRunner == nil {
		return nil, &CodeError{Code: "E_JOB_TYPE",
			Message: "this agent does not support image capture (update to >= 0.6.0)"}
	}
	var payload contracts.ImageJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	return e.imageRunner.Capture(ctx, opts.Credentials, payload, func(percent int, msg string, bytesDone int64) {
		e.progress(opts, Progress{Percent: percent, Message: msg, BytesDone: bytesDone, BytesTotal: bytesDone})
		e.log(opts, "info", msg)
	})
}

func (e *Executor) executeBackup(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	var payload contracts.BackupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	if len(payload.Paths) == 0 {
		return nil, &CodeError{Code: "E_PLAN_EMPTY", Message: "the plan has no paths"}
	}

	start := time.Now()
	result := contracts.BackupJobResult{Snapshots: make([]contracts.SnapshotSummary, 0, len(payload.Paths))}
	if payload.Retention != nil {
		result.RetentionNote = "retention policy applied to the plan paths"
	}

	for i, p := range payload.Paths {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		base := (i * 100) / len(payload.Paths)
		e.progress(opts, Progress{Percent: base, Message: "capturando " + p, BytesDone: result.BytesTotal})
		e.log(opts, "info", fmt.Sprintf("starting capture of %s", p))

		res, err := e.Runner.Snapshot(ctx, SnapshotRequest{
			Path:        p,
			JobID:       job.ID,
			PlanID:      payload.PlanID,
			Excludes:    payload.Excludes,
			Retention:   payload.Retention,
			Credentials: opts.Credentials,
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
			}
			return nil, normalizeRunnerError(err)
		}
		result.Snapshots = append(result.Snapshots, res.Summary)
		result.BytesTotal += res.Summary.SizeBytes
		if res.KopiaVersion != "" {
			result.KopiaVersion = res.KopiaVersion
		}

		done := ((i + 1) * 100) / len(payload.Paths)
		e.progress(opts, Progress{
			Percent: done, Message: fmt.Sprintf("capturado %s", p),
			BytesDone: result.BytesTotal, BytesTotal: result.BytesTotal,
		})
		e.log(opts, "info", fmt.Sprintf("capture completed of %s (%d bytes)", p, res.Summary.SizeBytes))
	}

	result.DurationMS = time.Since(start).Milliseconds()
	out, err := json.Marshal(result)
	if err != nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "could not serialize the result"}
	}
	return out, nil
}

func (e *Executor) executeRestore(ctx context.Context, job contracts.JobView, opts RunOptions) (json.RawMessage, error) {
	var payload contracts.RestoreJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "invalid job payload"}
	}
	sourceID := strings.TrimSpace(payload.SnapshotID)
	if sourceID == "" {
		sourceID = strings.TrimSpace(payload.RootObjectID)
	}
	if sourceID == "" {
		return nil, &CodeError{Code: "E_PAYLOAD", Message: "the restore job does not specify a snapshot"}
	}

	items := payload.Items
	if len(items) == 0 {
		items = []string{""}
	}
	for _, item := range items {
		if item != "" {
			if err := ValidateRestoreItem(item); err != nil {
				return nil, err
			}
		}
	}

	baseDest := payload.Destination
	if payload.InPlace {
		baseDest = payload.SourcePath
	}
	if err := ValidateRestoreDestination(baseDest, payload.InPlace); err != nil {
		return nil, err
	}

	start := time.Now()
	verify := payload.Verify == nil || *payload.Verify
	allVerified := true
	result := contracts.RestoreJobResult{Restored: make([]contracts.RestoredItem, 0, len(items))}
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		dest := baseDest
		if item != "" {
			dest = filepath.Join(baseDest, filepath.FromSlash(item))
		}
		if !payload.Overwrite {
			if exists, err := pathExists(dest); err != nil || exists {
				return nil, &CodeError{
					Code:    "E_RESTORE_DEST",
					Message: "the destination already exists and overwriting is not allowed: " + dest,
				}
			}
		}
		if item != "" {
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return nil, &CodeError{Code: "E_RESTORE_DEST", Message: "could not create the destination directory: " + err.Error()}
			}
		}

		source := sourceID
		label := "restaurando snapshot completo"
		if item != "" {
			source = sourceID + "/" + item
			label = "restaurando " + item
		}
		e.progress(opts, Progress{Percent: (i * 100) / len(items), Message: label})
		e.log(opts, "info", label+" en "+dest)

		res, err := e.Runner.Restore(ctx, RestoreSpec{
			Source:      source,
			Destination: dest,
			Overwrite:   payload.Overwrite,
			Credentials: opts.Credentials,
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
			}
			return nil, normalizeRunnerError(err)
		}

		ri := contracts.RestoredItem{
			Item:        item,
			Destination: dest,
			Files:       res.Files,
			Dirs:        res.Dirs,
			Bytes:       res.Bytes,
		}
		if verify {
			if rv, ok := e.Runner.(RestoreVerifier); ok {
				e.progress(opts, Progress{Percent: ((i * 100) + 75) / len(items), Message: "verificando SHA-256 bit a bit en " + dest})
				e.log(opts, "info", "verificando integridad bit a bit en "+dest)
				var itemsArg []string
				if item != "" {
					itemsArg = []string{item}
				}
				rep, verr := rv.VerifyRestored(ctx, VerifyRestoreSpec{
					Source:           sourceID,
					ManifestObjectID: payload.ManifestObjectID,
					Items:            itemsArg,
					Destination:      dest,
					Credentials:      opts.Credentials,
				})
				if verr != nil {
					if ctx.Err() != nil {
						return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
					}
					return nil, &CodeError{Code: "E_RESTORE_VERIFY", Message: "bit-for-bit verification failed: " + verr.Error()}
				}
				ri.Verified = true
				ri.VerifiedFiles = rep.FilesChecked
				ri.VerifiedBytes = rep.BytesChecked
				ri.RootSHA256 = rep.RootSHA256
				e.log(opts, "info", fmt.Sprintf("bit-for-bit verification OK at %s (%d files, %d bytes)", dest, rep.FilesChecked, rep.BytesChecked))
			} else {
				allVerified = false
			}
		} else {
			allVerified = false
		}

		result.Restored = append(result.Restored, ri)
		e.progress(opts, Progress{Percent: ((i + 1) * 100) / len(items), Message: "restaurado " + dest})
		e.log(opts, "info", fmt.Sprintf("restore completed at %s (%d files)", dest, res.Files))
	}

	result.Verified = verify && allVerified
	result.DurationMS = time.Since(start).Milliseconds()
	out, err := json.Marshal(result)
	if err != nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "could not serialize the result"}
	}
	return out, nil
}

// ValidateRestoreItem comprueba que un elemento sea relativo al snapshot y no
// permita salir de él. Acepta separador "/" (y "\" por compatibilidad Windows).
func ValidateRestoreItem(item string) error {
	s := strings.TrimSpace(item)
	if s == "" {
		return &CodeError{Code: "E_PAYLOAD", Message: "empty restore item"}
	}
	norm := strings.ReplaceAll(s, `\`, "/")
	if strings.HasPrefix(norm, "/") || isAbsPattern(norm, true) {
		return &CodeError{Code: "E_PAYLOAD", Message: "the restore item cannot be absolute: " + item}
	}
	clean := path.Clean(norm)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return &CodeError{Code: "E_PAYLOAD", Message: "the restore item escapes the snapshot: " + item}
	}
	for _, part := range strings.Split(norm, "/") {
		if part == ".." {
			return &CodeError{Code: "E_PAYLOAD", Message: "the restore item escapes the snapshot: " + item}
		}
	}
	return nil
}

// ValidateRestoreDestination exige un destino absoluto (salvo restauración
// en el sitio, donde la base es SourcePath y también debe ser absoluta).
func ValidateRestoreDestination(dest string, inPlace bool) error {
	if strings.TrimSpace(dest) == "" {
		if inPlace {
			return &CodeError{Code: "E_RESTORE_DEST", Message: "in-place restore requires source_path"}
		}
		return &CodeError{Code: "E_RESTORE_DEST", Message: "the restore destination is required"}
	}
	if !filepath.IsAbs(dest) {
		return &CodeError{Code: "E_RESTORE_DEST", Message: "the destination must be an absolute path: " + dest}
	}
	return nil
}

func pathExists(p string) (bool, error) {
	_, err := os.Lstat(p)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return true, err
}

func (e *Executor) progress(opts RunOptions, p Progress) {
	if opts.Progress != nil {
		opts.Progress(p)
	}
}

func (e *Executor) log(opts RunOptions, level, message string) {
	if opts.Log != nil {
		opts.Log(level, message)
	}
	if e.Log != nil {
		switch level {
		case "warn":
			e.Log.Warn(message)
		case "error":
			e.Log.Error(message)
		default:
			e.Log.Info(message)
		}
	}
}

func normalizeRunnerError(err error) error {
	var ce *CodeError
	if errors.As(err, &ce) {
		return ce
	}
	return &CodeError{Code: "E_KOPIA_FAILED", Message: err.Error()}
}
