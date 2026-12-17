package vmware

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	pbmsim "github.com/vmware/govmomi/pbm/simulator"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

func simVPXWithKeyProvider(t *testing.T, providerID string) *Client {
	t.Helper()
	m := simulator.VPX()
	u, caPEM := startSim(t, m)
	m.Service.RegisterSDK(pbmsim.New())

	if providerID != "" {
		cm := m.Map().CryptoManager()
		prev := append([]types.KmipClusterInfo(nil), cm.KmipServers...)
		cm.KmipServers = append(cm.KmipServers, types.KmipClusterInfo{
			ClusterId:    types.KeyProviderId{Id: providerID},
			UseAsDefault: true,
		})
		t.Cleanup(func() {
			cm.KmipServers = prev
		})
	}

	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close(context.Background())
	})
	return c
}

func TestEncryptionProfileIDSim(t *testing.T) {
	c := simVPXWithKeyProvider(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	got, err := c.EncryptionProfileID(ctx)
	if err != nil {
		t.Fatalf("EncryptionProfileID: %v", err)
	}
	if got != pbmsim.DefaultEncryptionProfileID {
		t.Fatalf("EncryptionProfileID = %q; quería %q", got, pbmsim.DefaultEncryptionProfileID)
	}
}

func TestEncryptVMAndAttachTPMSim(t *testing.T) {
	const wantProvider = "nkp-test-default"
	c := simVPXWithKeyProvider(t, wantProvider)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	gotProvider, err := c.DefaultKeyProviderID(ctx)
	if err != nil {
		t.Fatalf("DefaultKeyProviderID: %v", err)
	}
	if gotProvider != wantProvider {
		t.Fatalf("DefaultKeyProviderID = %q; quería %q", gotProvider, wantProvider)
	}

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(inv.VMs) < 2 {
		t.Fatalf("se esperaban al menos 2 VMs en VPX simulator; hay %d", len(inv.VMs))
	}

	// VM 1: AttachTPM (flujo completo usado por restoreNew).
	vm1Info := inv.VMs[0]
	if vm1Info.PowerState != string(types.VirtualMachinePowerStatePoweredOff) {
		if err := c.PowerOff(ctx, vm1Info.MoRefID); err != nil {
			t.Fatalf("PowerOff vm1: %v", err)
		}
	}
	vm1, err := c.findVMByName(ctx, vm1Info.Name)
	if err != nil {
		t.Fatalf("findVMByName vm1: %v", err)
	}
	if err := c.AttachTPM(ctx, vm1); err != nil {
		t.Fatalf("AttachTPM: %v", err)
	}
	var mvm1 mo.VirtualMachine
	if err := vm1.Properties(ctx, vm1.Reference(), []string{"config.hardware.device"}, &mvm1); err != nil {
		t.Fatalf("Properties vm1: %v", err)
	}
	hasTPM := false
	for _, dev := range mvm1.Config.Hardware.Device {
		if _, ok := dev.(*types.VirtualTPM); ok {
			hasTPM = true
			break
		}
	}
	if !hasTPM {
		t.Fatalf("la VM no tiene dispositivo VirtualTPM tras AttachTPM")
	}

	// VM 2: EncryptVM con política SPBM (VirtualMachineDefinedProfileSpec).
	vm2Info := inv.VMs[1]
	if vm2Info.PowerState != string(types.VirtualMachinePowerStatePoweredOff) {
		if err := c.PowerOff(ctx, vm2Info.MoRefID); err != nil {
			t.Fatalf("PowerOff vm2: %v", err)
		}
	}
	vm2, err := c.findVMByName(ctx, vm2Info.Name)
	if err != nil {
		t.Fatalf("findVMByName vm2: %v", err)
	}
	if err := c.EncryptVM(ctx, vm2); err != nil {
		t.Fatalf("EncryptVM: %v", err)
	}
	var mvm2 mo.VirtualMachine
	if err := vm2.Properties(ctx, vm2.Reference(), []string{"config.keyId"}, &mvm2); err != nil {
		t.Fatalf("Properties vm2: %v", err)
	}
	if mvm2.Config.KeyId == nil || mvm2.Config.KeyId.KeyId == "" {
		t.Fatalf("la VM no quedó cifrada tras EncryptVM (KeyId=%v)", mvm2.Config.KeyId)
	}
}

func TestAttachTPMWithFallbacks(t *testing.T) {
	ctx := context.Background()

	t.Run("stage1_succeeds_without_fallback", func(t *testing.T) {
		var calls []string
		err := attachTPMWith(
			ctx,
			func(context.Context) error { calls = append(calls, "addOnly"); return nil },
			func(context.Context) error { calls = append(calls, "addWithCrypto"); return nil },
			func(context.Context) error { calls = append(calls, "encryptThenAdd"); return nil },
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(calls, ",") != "addOnly" {
			t.Fatalf("calls = %v; want [addOnly]", calls)
		}
	})

	t.Run("stage2_fallback_succeeds", func(t *testing.T) {
		var calls []string
		err := attachTPMWith(
			ctx,
			func(context.Context) error { calls = append(calls, "addOnly"); return errors.New("boom1") },
			func(context.Context) error { calls = append(calls, "addWithCrypto"); return nil },
			func(context.Context) error { calls = append(calls, "encryptThenAdd"); return nil },
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(calls, ",") != "addOnly,addWithCrypto" {
			t.Fatalf("calls = %v; want [addOnly addWithCrypto]", calls)
		}
	})

	t.Run("stage3_spbm_fallback_succeeds", func(t *testing.T) {
		var calls []string
		err := attachTPMWith(
			ctx,
			func(context.Context) error { calls = append(calls, "addOnly"); return errors.New("boom1") },
			func(context.Context) error { calls = append(calls, "addWithCrypto"); return errors.New("boom2") },
			func(context.Context) error { calls = append(calls, "encryptThenAdd"); return nil },
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(calls, ",") != "addOnly,addWithCrypto,encryptThenAdd" {
			t.Fatalf("calls = %v; want [addOnly addWithCrypto encryptThenAdd]", calls)
		}
	})

	t.Run("canceled_context_stops_early", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		var calls []string
		err := attachTPMWith(
			cctx,
			func(context.Context) error {
				calls = append(calls, "addOnly")
				cancel()
				return errors.New("canceled")
			},
			func(context.Context) error { calls = append(calls, "addWithCrypto"); return nil },
			func(context.Context) error { calls = append(calls, "encryptThenAdd"); return nil },
		)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Join(calls, ",") != "addOnly" {
			t.Fatalf("calls = %v; want [addOnly]", calls)
		}
	})

	t.Run("all_stages_fail_preserves_diagnostics", func(t *testing.T) {
		err := attachTPMWith(
			ctx,
			func(context.Context) error { return errors.New("err-direct") },
			func(context.Context) error { return errors.New("err-crypto") },
			func(context.Context) error { return errors.New("err-spbm") },
		)
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		for _, want := range []string{"err-direct", "err-crypto", "err-spbm"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error %q missing %q", msg, want)
			}
		}
	})
}
