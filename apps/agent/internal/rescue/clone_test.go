package rescue

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testMiB int64 = 1 << 20
const testGiB int64 = 1 << 30

func TestClassifyPartition(t *testing.T) {
	cases := []struct {
		name       string
		p          PartitionInfo
		wantRole   string
		wantResize bool
		wantShrink bool
	}{
		{"gpt esp", PartitionInfo{PartType: cloneGUIDEFI, FSType: "vfat"}, "esp", false, false},
		{"mbr esp", PartitionInfo{PartType: "0xef", FSType: "vfat"}, "esp", false, false},
		{"gpt msr", PartitionInfo{PartType: cloneGUIDMSR}, "msr", false, false},
		{"bios boot", PartitionInfo{PartType: cloneGUIDBIOSBoot}, "bios_boot", false, false},
		{"gpt recovery", PartitionInfo{PartType: cloneGUIDRecovery, FSType: "ntfs"}, "recovery", false, false},
		{"mbr recovery", PartitionInfo{PartType: "0x27", FSType: "ntfs"}, "recovery", false, false},
		{"gpt swap", PartitionInfo{PartType: cloneGUIDSwap, FSType: "swap"}, "swap", false, false},
		{"fs swap", PartitionInfo{FSType: "swap"}, "swap", false, false},
		{"luks", PartitionInfo{FSType: "crypto_LUKS"}, "data", false, false},
		{"lvm", PartitionInfo{FSType: "LVM2_member"}, "data", false, false},
		{"raid", PartitionInfo{FSType: "linux_raid_member"}, "data", false, false},
		{"ext4", PartitionInfo{FSType: "ext4"}, "data", true, true},
		{"xfs", PartitionInfo{FSType: "xfs"}, "data", true, true},
		{"btrfs", PartitionInfo{FSType: "btrfs"}, "data", true, true},
		{"ntfs without min", PartitionInfo{FSType: "ntfs"}, "data", true, false},
		{"ntfs with min", PartitionInfo{FSType: "ntfs", MinBytes: 20 * testGiB}, "data", true, true},
	}
	for _, tc := range cases {
		role, resz, shrink := ClassifyPartition(tc.p)
		if role != tc.wantRole || resz != tc.wantResize || shrink != tc.wantShrink {
			t.Errorf("%s: got (%q, %v, %v), want (%q, %v, %v)",
				tc.name, role, resz, shrink, tc.wantRole, tc.wantResize, tc.wantShrink)
		}
	}
}

func TestPartitionDevicePath(t *testing.T) {
	cases := map[string]string{
		"/dev/sda|1":     "/dev/sda1",
		"/dev/vda|2":     "/dev/vda2",
		"/dev/nvme0n1|1": "/dev/nvme0n1p1",
		"/dev/mmcblk0|3": "/dev/mmcblk0p3",
		"/dev/loop0|1":   "/dev/loop0p1",
	}
	for in, want := range cases {
		dev, _ := splitPipe(in)
		num := 1
		if strings.HasSuffix(in, "|2") {
			num = 2
		} else if strings.HasSuffix(in, "|3") {
			num = 3
		}
		if got := partitionDevicePath(dev, num); got != want {
			t.Errorf("partitionDevicePath(%q, %d) = %q, want %q", dev, num, got, want)
		}
	}
}

func splitPipe(s string) (string, string) {
	a, b, _ := strings.Cut(s, "|")
	return a, b
}

func TestParseSizeInput(t *testing.T) {
	orig := int64(50) * testGiB
	max := int64(100) * testGiB

	tests := []struct {
		raw     string
		want    int64
		wantErr bool
	}{
		{"orig", orig, false},
		{"keep", orig, false},
		{"max", max, false},
		{"rest", max, false},
		{"50%", alignDown(50*testGiB, cloneAlignBytes), false},
		{"120GiB", 120 * testGiB, false},
		{"500MiB", 500 * testMiB, false},
		{"120G", alignDown(120_000_000_000, cloneAlignBytes), false},
		{"500M", alignDown(500_000_000, cloneAlignBytes), false},
		{"1.5TiB", int64(1.5 * float64(1<<40)), false},
		{"1024KiB", 1 * testMiB, false},
		{"", 0, true},
		{"0G", 0, true},
		{"-10G", 0, true},
		{"150%", 0, true},
		{"10X", 0, true},
	}
	for _, tc := range tests {
		got, err := ParseSizeInput(tc.raw, orig, max)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseSizeInput(%q): expected error, got %d", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseSizeInput(%q): unexpected error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseSizeInput(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func sampleLinuxGPT(totalGiB int64) DiskLayout {
	return DiskLayout{
		Path:       "/dev/sda",
		Table:      "gpt",
		SectorSize: 512,
		SizeBytes:  totalGiB * testGiB,
		Partitions: []PartitionInfo{
			{Number: 1, Path: "/dev/sda1", StartBytes: 1 * testMiB, SizeBytes: 512 * testMiB, PartType: cloneGUIDEFI, FSType: "vfat", Role: "esp"},
			{Number: 2, Path: "/dev/sda2", StartBytes: 513 * testMiB, SizeBytes: 40 * testGiB, FSType: "ext4", Role: "data", UsedBytes: 10 * testGiB, MinBytes: 12 * testGiB, Resizable: true, Shrinkable: true},
			{Number: 3, Path: "/dev/sda3", StartBytes: 513*testMiB + 40*testGiB, SizeBytes: 60 * testGiB, FSType: "xfs", Role: "data", UsedBytes: 15 * testGiB, MinBytes: 18 * testGiB, Resizable: true, Shrinkable: true},
		},
	}
}

func sampleWindowsGPT(totalGiB int64) DiskLayout {
	return DiskLayout{
		Path:       "/dev/sda",
		Table:      "gpt",
		SectorSize: 512,
		SizeBytes:  totalGiB * testGiB,
		Partitions: []PartitionInfo{
			{Number: 1, Path: "/dev/sda1", StartBytes: 1 * testMiB, SizeBytes: 100 * testMiB, PartType: cloneGUIDEFI, FSType: "vfat", Role: "esp"},
			{Number: 2, Path: "/dev/sda2", StartBytes: 101 * testMiB, SizeBytes: 16 * testMiB, PartType: cloneGUIDMSR, Role: "msr"},
			{Number: 3, Path: "/dev/sda3", StartBytes: 117 * testMiB, SizeBytes: 98 * testGiB, FSType: "ntfs", Role: "data", UsedBytes: 30 * testGiB, MinBytes: 32 * testGiB, Resizable: true, Shrinkable: true},
			{Number: 4, Path: "/dev/sda4", StartBytes: 117*testMiB + 98*testGiB, SizeBytes: 512 * testMiB, PartType: cloneGUIDRecovery, FSType: "ntfs", Role: "recovery"},
		},
	}
}

func TestBuildClonePlanSameSizeKeep(t *testing.T) {
	src := sampleLinuxGPT(102)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 102 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeKeep, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !plan.RawWholeDisk {
		t.Fatal("expected RawWholeDisk=true for same-size keep")
	}
}

func TestBuildClonePlanLargerExpandLastShiftsRecovery(t *testing.T) {
	src := sampleWindowsGPT(100)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 250 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeExpandLast, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.RawWholeDisk {
		t.Fatal("expected partition-level plan for expand-last")
	}
	if len(plan.Partitions) != 4 {
		t.Fatalf("expected 4 partitions, got %d", len(plan.Partitions))
	}
	cPart := plan.Partitions[2]
	recPart := plan.Partitions[3]
	if cPart.Op != OpCopyAndGrow || cPart.TargetSize <= cPart.Source.SizeBytes {
		t.Fatalf("expected C: to grow, got op=%s size=%d", cPart.Op, cPart.TargetSize)
	}
	if recPart.Op != OpRawCopy || recPart.TargetSize != recPart.Source.SizeBytes {
		t.Fatalf("expected Recovery to stay fixed, got op=%s size=%d", recPart.Op, recPart.TargetSize)
	}
	if recPart.TargetStart != cPart.TargetStart+cPart.TargetSize {
		t.Fatalf("expected Recovery to follow expanded C:, got start=%d want=%d",
			recPart.TargetStart, cPart.TargetStart+cPart.TargetSize)
	}
}

func TestBuildClonePlanLargerProportional(t *testing.T) {
	src := sampleLinuxGPT(102)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 202 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeProportional, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.Partitions[0].Op != OpRawCopy {
		t.Fatalf("ESP must stay raw-copy, got %s", plan.Partitions[0].Op)
	}
	if plan.Partitions[1].Op != OpCopyAndGrow || plan.Partitions[2].Op != OpCopyAndGrow {
		t.Fatalf("both data partitions should grow: %+v", plan.Partitions)
	}
	if plan.Partitions[2].TargetSize <= plan.Partitions[1].TargetSize {
		t.Fatalf("larger source partition should remain larger after proportional grow: p2=%d p3=%d",
			plan.Partitions[1].TargetSize, plan.Partitions[2].TargetSize)
	}
}

func TestBuildClonePlanSmallerKeepWhenFits(t *testing.T) {
	src := sampleLinuxGPT(120) // particiones terminan en ~100.5 GiB
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 105 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeKeep, nil)
	if err != nil {
		t.Fatalf("expected keep to succeed when partitions fit: %v", err)
	}
	if plan.RawWholeDisk {
		t.Fatal("expected RawWholeDisk=false when target disk is smaller than source")
	}
	for _, pp := range plan.Partitions {
		if pp.Op != OpRawCopy || pp.TargetSize != pp.Source.SizeBytes {
			t.Fatalf("expected raw-copy at original size, got %+v", pp)
		}
	}
}

func TestBuildClonePlanSmallerProportionalLinuxShrink(t *testing.T) {
	src := sampleLinuxGPT(102)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 60 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeProportional, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.RequiresSourceShrink {
		t.Fatal("Linux ext4/xfs shrink uses file copy and must not modify source disk")
	}
	if plan.Partitions[1].Op != OpShrinkFileCopy || plan.Partitions[2].Op != OpShrinkFileCopy {
		t.Fatalf("expected OpShrinkFileCopy for both partitions: p2=%s p3=%s",
			plan.Partitions[1].Op, plan.Partitions[2].Op)
	}
}

func TestBuildClonePlanSmallerProportionalFloorClamp(t *testing.T) {
	src := DiskLayout{
		Path:       "/dev/sda",
		Table:      "gpt",
		SectorSize: 512,
		SizeBytes:  100 * testGiB,
		Partitions: []PartitionInfo{
			{Number: 1, StartBytes: 1 * testMiB, SizeBytes: 50 * testGiB, FSType: "ext4", Role: "data", MinBytes: 35 * testGiB, Resizable: true, Shrinkable: true},
			{Number: 2, StartBytes: 1*testMiB + 50*testGiB, SizeBytes: 50 * testGiB, FSType: "ext4", Role: "data", MinBytes: 5 * testGiB, Resizable: true, Shrinkable: true},
		},
	}
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 50 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeProportional, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.Partitions[0].TargetSize < 35*testGiB {
		t.Fatalf("partition 1 violated minimum floor: %d < %d", plan.Partitions[0].TargetSize, 35*testGiB)
	}
	if plan.Partitions[1].TargetSize < 5*testGiB {
		t.Fatalf("partition 2 violated minimum floor: %d < %d", plan.Partitions[1].TargetSize, 5*testGiB)
	}
}

func TestBuildClonePlanSmallerProportionalNTFSRequiresSourceShrink(t *testing.T) {
	src := sampleWindowsGPT(100)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 60 * testGiB}
	plan, err := BuildClonePlan(src, target, CloneModeProportional, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !plan.RequiresSourceShrink {
		t.Fatal("expected RequiresSourceShrink=true for NTFS shrink")
	}
	if plan.Partitions[2].Op != OpShrinkNTFS {
		t.Fatalf("expected OpShrinkNTFS for C:, got %s", plan.Partitions[2].Op)
	}
}

func TestBuildClonePlanSmallerInsufficientSpace(t *testing.T) {
	src := sampleLinuxGPT(102)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 20 * testGiB}
	if _, err := BuildClonePlan(src, target, CloneModeProportional, nil); err == nil {
		t.Fatal("expected error when minimum required space exceeds target")
	}
}

func TestBuildClonePlanCustomMode(t *testing.T) {
	src := sampleLinuxGPT(102)
	target := CandidateDisk{Path: "/dev/sdb", SizeBytes: 150 * testGiB}
	custom := map[int]int64{
		2: 50 * testGiB,
		3: 80 * testGiB,
	}
	plan, err := BuildClonePlan(src, target, CloneModeCustom, custom)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.Partitions[1].TargetSize != 50*testGiB || plan.Partitions[2].TargetSize != 80*testGiB {
		t.Fatalf("custom sizes not applied: p2=%d p3=%d",
			plan.Partitions[1].TargetSize, plan.Partitions[2].TargetSize)
	}
	// Rechazar tamaño menor al mínimo.
	if _, err := BuildClonePlan(src, target, CloneModeCustom, map[int]int64{2: 5 * testGiB}); err == nil {
		t.Fatal("expected error for partition below minimum")
	}
	// Rechazar suma superior al espacio útil.
	if _, err := BuildClonePlan(src, target, CloneModeCustom, map[int]int64{2: 100 * testGiB, 3: 100 * testGiB}); err == nil {
		t.Fatal("expected error for total exceeding target usable space")
	}
}

func TestExecuteClonePlanRawAndGuards(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "diskA.img")
	dstPath := filepath.Join(dir, "diskB.img")

	payload := bytes.Repeat([]byte("BDR-CLONE-TEST-DATA-0123456789ABCDEF"), 2048)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	plan := &ClonePlan{
		Source:       DiskLayout{Path: srcPath, Table: "raw", SizeBytes: int64(len(payload))},
		Target:       CandidateDisk{Path: dstPath, SizeBytes: int64(len(payload))},
		Mode:         CloneModeKeep,
		RawWholeDisk: true,
	}
	var phases []string
	err := ExecuteClonePlan(context.Background(), plan, CloneExecOptions{
		Verify: true,
		Progress: func(p CloneProgress) {
			phases = append(phases, p.Phase)
		},
	})
	if err != nil {
		t.Fatalf("ExecuteClonePlan raw failed: %v", err)
	}
	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("cloned disk content does not match source")
	}
	if len(phases) == 0 {
		t.Fatal("expected progress callbacks")
	}

	// Guard: rechazar shrink de NTFS si AllowSourceShrink es false.
	shrinkPlan := &ClonePlan{
		Source:               DiskLayout{Path: srcPath, SizeBytes: int64(len(payload))},
		Target:               CandidateDisk{Path: dstPath, SizeBytes: int64(len(payload))},
		RequiresSourceShrink: true,
	}
	if err := ExecuteClonePlan(context.Background(), shrinkPlan, CloneExecOptions{}); err == nil {
		t.Fatal("expected error when RequiresSourceShrink=true and AllowSourceShrink=false")
	}
}

func TestUsageParsers(t *testing.T) {
	ntfsOut := `ntfsresize v2022.10.3 (libntfs-3g)
Device name        : /dev/sda3
NTFS volume version: 3.1
Current volume size: 105226698752 bytes (105227 MB)
Space in use       : 31457280000 bytes (31458 MB)
You might resize at 32123456789 bytes or 32124 MB (freeing 73103 MB).`
	if got, ok := parseNTFSResizeMin(ntfsOut); !ok || got != 32123456789 {
		t.Fatalf("parseNTFSResizeMin = (%d, %v), want (32123456789, true)", got, ok)
	}

	dumpOut := `dumpe2fs 1.47.0 (5-Feb-2023)
Block count:              1048576
Free blocks:              524288
Block size:               4096`
	wantUsed := int64(524288) * 4096
	if got, ok := parseDumpe2fsUsed(dumpOut); !ok || got != wantUsed {
		t.Fatalf("parseDumpe2fsUsed = (%d, %v), want (%d, true)", got, ok, wantUsed)
	}
}
