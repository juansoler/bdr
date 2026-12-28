package diskresize

import "testing"

const testGiB int64 = 1 << 30

func TestBuildClonePlan_AutoExpandAndShrink(t *testing.T) {
	src := DiskLayout{
		Path:       "/dev/nbd0",
		Table:      "gpt",
		SectorSize: 512,
		SizeBytes:  500 * testGiB,
		Partitions: []PartitionInfo{
			{Number: 1, StartBytes: 1 << 20, SizeBytes: 512 << 20, PartType: cloneGUIDEFI, Role: "esp", Resizable: false},
			{Number: 2, StartBytes: 513 << 20, SizeBytes: 499 * testGiB, FSType: "ext4", Role: "data", UsedBytes: 100 * testGiB, MinBytes: 110 * testGiB, Resizable: true, Shrinkable: true},
		},
	}

	// Ampliar 500 GiB -> 800 GiB con auto => expand-last.
	growPlan, err := BuildClonePlan(src, TargetDisk{Path: "/dev/sdb", SizeBytes: 800 * testGiB}, CloneModeAuto, nil)
	if err != nil {
		t.Fatalf("auto grow failed: %v", err)
	}
	if growPlan.Mode != CloneModeExpandLast {
		t.Fatalf("expected expand-last, got %s", growPlan.Mode)
	}
	if growPlan.Partitions[1].Op != OpCopyAndGrow {
		t.Fatalf("expected OpCopyAndGrow, got %s", growPlan.Partitions[1].Op)
	}
	if growPlan.Partitions[1].TargetSize <= 499*testGiB {
		t.Fatalf("expected grown size > 499 GiB, got %d", growPlan.Partitions[1].TargetSize)
	}

	// Reducir 500 GiB -> 250 GiB con auto => proportional.
	shrinkPlan, err := BuildClonePlan(src, TargetDisk{Path: "/dev/sdb", SizeBytes: 250 * testGiB}, CloneModeAuto, nil)
	if err != nil {
		t.Fatalf("auto shrink failed: %v", err)
	}
	if shrinkPlan.Mode != CloneModeProportional {
		t.Fatalf("expected proportional, got %s", shrinkPlan.Mode)
	}
	if shrinkPlan.Partitions[1].Op != OpShrinkFileCopy {
		t.Fatalf("expected OpShrinkFileCopy, got %s", shrinkPlan.Partitions[1].Op)
	}
	if shrinkPlan.Partitions[1].TargetSize >= 250*testGiB || shrinkPlan.Partitions[1].TargetSize < 110*testGiB {
		t.Fatalf("unexpected shrunk size: %d", shrinkPlan.Partitions[1].TargetSize)
	}

	// Reducir por debajo del mínimo (100 GiB) => error.
	if _, err := BuildClonePlan(src, TargetDisk{Path: "/dev/sdb", SizeBytes: 100 * testGiB}, CloneModeAuto, nil); err == nil {
		t.Fatal("expected error when shrinking below used/min bytes")
	}
}

func TestClassifyPartition_NonResizable(t *testing.T) {
	for _, fs := range []string{"crypto_luks", "lvm2_member", "linux_raid_member", "zfs_member"} {
		_, resizable, shrinkable := ClassifyPartition(PartitionInfo{FSType: fs})
		if resizable || shrinkable {
			t.Errorf("fs %s should not be resizable/shrinkable", fs)
		}
	}
}
