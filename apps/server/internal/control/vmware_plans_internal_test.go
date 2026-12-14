// Planes VMware: RPO (fase 9). Test interno porque evaluateRPOAlerts no está
// exportado; el resto del ciclo de planes está en vmware_plans_test.go
// (package control_test).
package control

import (
	"context"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func TestVMwarePlanRPOAlerta(t *testing.T) {
	srv, baseNow := newTestControlServer(t)
	now := baseNow
	srv.Now = func() time.Time { return now }

	enrolled := now.Add(-30 * time.Hour)
	if err := srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a-vmw"] = &store.Agent{
			ID: "a-vmw", Hostname: "worker-vmw", EnrolledAt: enrolled, LastSeenAt: &now,
		}
		st.VMware["inst-rpo"] = &store.VMwareInstance{
			ID: "inst-rpo", Name: "esxi-rpo", AgentID: "a-vmw", CreatedAt: enrolled,
		}
		st.VMwarePlans["p-vmw"] = &store.VMwarePlan{
			ID: "p-vmw", InstanceID: "inst-rpo", VMMoRef: "vm-9", VMName: "srv01",
			BackupType: "full", Schedule: "0 * * * *", StorageTargetID: "tgt",
			Enabled: true, RPOHours: 1, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Punto viejo (3 h > 1 h de RPO) → alerta abierta.
	if err := srv.Store.Update(context.Background(), func(st *store.State) error {
		old := now.Add(-3 * time.Hour)
		st.RestorePoints["rp-old"] = &store.RestorePoint{
			ID: "rp-old", AgentID: "a-vmw", Kind: "vmware", CreatedAt: old, EndTime: old,
			VMware: &store.VMwareBackupMeta{InstanceID: "inst-rpo", VMMoRef: "vm-9", ManifestID: "m-old", BackupType: "full"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srv.evaluateRPOAlerts(context.Background(), now)

	var open bool
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		al := st.AlertByKey("rpo-breached:vmw:p-vmw")
		open = al != nil && al.State == contracts.AlertOpen
		return nil
	})
	if !open {
		t.Fatal("sin alerta RPO VMware con el RPO vencido")
	}

	// Punto fresco → auto-resolución.
	if err := srv.Store.Update(context.Background(), func(st *store.State) error {
		fresh := now.Add(-10 * time.Minute)
		st.RestorePoints["rp-new"] = &store.RestorePoint{
			ID: "rp-new", AgentID: "a-vmw", Kind: "vmware", CreatedAt: fresh, EndTime: fresh,
			VMware: &store.VMwareBackupMeta{InstanceID: "inst-rpo", VMMoRef: "vm-9", ManifestID: "m-new", BackupType: "full"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srv.evaluateRPOAlerts(context.Background(), now)

	var resolved bool
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		al := st.AlertByKey("rpo-breached:vmw:p-vmw")
		resolved = al == nil || al.State == contracts.AlertResolved
		return nil
	})
	if !resolved {
		t.Fatal("la alerta RPO debería auto-resolverse con un punto fresco")
	}
}

// TestVMwarePlanScheduledLaunch: el programador lanza el job del plan vencido
// y avanza NextRunAt; con la VM ocupada no avanza.
func TestVMwarePlanScheduledLaunch(t *testing.T) {
	srv, baseNow := newTestControlServer(t)
	now := baseNow
	srv.Now = func() time.Time { return now }

	if err := srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a-sched"] = &store.Agent{
			ID: "a-sched", Hostname: "worker-sched", EnrolledAt: now.Add(-time.Hour), LastSeenAt: &now,
			Capabilities: []string{contracts.CapabilityVMware, contracts.CapabilityVMwareCBT},
		}
		st.VMware["inst-sched"] = &store.VMwareInstance{
			ID: "inst-sched", Name: "esxi-sched", AgentID: "a-sched", CreatedAt: now.Add(-time.Hour),
		}
		st.Storage["tgt-sched"] = &store.StorageTarget{ID: "tgt-sched", Name: "tgt", Enabled: true}
		st.VMwarePlans["p-sched"] = &store.VMwarePlan{
			ID: "p-sched", InstanceID: "inst-sched", VMMoRef: "vm-3", VMName: "srv02",
			BackupType: "full", Schedule: "0 * * * *", StorageTargetID: "tgt-sched",
			Enabled: true, NextRunAt: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	srv.runSchedulerTick(context.Background())

	var launched, advanced bool
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		p := st.VMwarePlans["p-sched"]
		launched = p.LastJobID != ""
		advanced = p.NextRunAt.After(now)
		return nil
	})
	if !launched || !advanced {
		t.Fatalf("el plan no se lanzó: launched=%v advanced=%v", launched, advanced)
	}
}
