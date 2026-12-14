package control

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func TestVMwareVMBusy(t *testing.T) {
	mem := store.NewMemory()
	backupPayload, _ := json.Marshal(contracts.BackupVMwareJobPayload{
		InstanceID: "inst-1", VMMoRef: "vm-1",
	})
	restorePayload, _ := json.Marshal(contracts.RestoreVMwareJobPayload{
		InstanceID: "inst-1", TargetVMID: "vm-2", Mode: "in_place",
	})
	crossPayload, _ := json.Marshal(contracts.RestoreVMwareJobPayload{
		InstanceID: "inst-1", TargetInstanceID: "inst-2", TargetVMID: "vm-2", Mode: "in_place",
	})
	if err := mem.Update(context.Background(), func(st *store.State) error {
		st.Jobs["backup"] = &store.Job{
			ID: "backup", Type: contracts.JobTypeVMwareBackup, State: store.JobRunning, Payload: backupPayload,
		}
		st.Jobs["restore"] = &store.Job{
			ID: "restore", Type: contracts.JobTypeVMwareRestore, State: store.JobPending, Payload: restorePayload,
		}
		st.Jobs["cross"] = &store.Job{
			ID: "cross", Type: contracts.JobTypeVMwareRestore, State: store.JobLeased, Payload: crossPayload,
		}
		st.Jobs["old"] = &store.Job{
			ID: "old", Type: contracts.JobTypeVMwareBackup, State: store.JobSucceeded, Payload: backupPayload,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	_ = mem.View(context.Background(), func(st *store.State) error {
		if id, busy := vmwareVMBusy(st, "inst-1", "vm-1"); !busy || id != "backup" {
			t.Fatalf("backup en curso no detectado: busy=%v id=%q", busy, id)
		}
		if id, busy := vmwareVMBusy(st, "inst-1", "vm-2"); !busy || id != "restore" {
			t.Fatalf("restore in_place local no detectado: busy=%v id=%q", busy, id)
		}
		if id, busy := vmwareVMBusy(st, "inst-2", "vm-2"); !busy || id != "cross" {
			t.Fatalf("restore cross-instancia no detectado: busy=%v id=%q", busy, id)
		}
		if _, busy := vmwareVMBusy(st, "inst-2", "vm-1"); busy {
			t.Fatal("otra instancia no debe bloquear la VM")
		}
		if _, busy := vmwareVMBusy(st, "inst-1", "vm-3"); busy {
			t.Fatal("una VM distinta no debe estar ocupada")
		}
		if _, busy := vmwareVMBusy(st, "inst-1", ""); busy {
			t.Fatal("sin moref no hay bloqueo")
		}
		return nil
	})
}
