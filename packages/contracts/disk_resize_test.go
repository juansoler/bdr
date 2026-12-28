package contracts

import "testing"

func TestNormalizeDiskResizeMode(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", DiskResizeModeAuto, false},
		{"auto", DiskResizeModeAuto, false},
		{"AUTO", DiskResizeModeAuto, false},
		{"expand-last", DiskResizeModeExpandLast, false},
		{"proportional", DiskResizeModeProportional, false},
		{"keep", DiskResizeModeKeep, false},
		{"shrink-only", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeDiskResizeMode(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("NormalizeDiskResizeMode(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeDiskResizeMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiskResizeSpecEffectiveSizeBytes(t *testing.T) {
	if got := (DiskResizeSpec{SizeBytes: 12345, SizeGiB: 10}).EffectiveSizeBytes(); got != 12345 {
		t.Fatalf("expected SizeBytes precedence, got %d", got)
	}
	if got := (DiskResizeSpec{SizeGiB: 250}).EffectiveSizeBytes(); got != 250<<30 {
		t.Fatalf("expected 250 GiB, got %d", got)
	}
	if got := (DiskResizeSpec{}).EffectiveSizeBytes(); got != 0 {
		t.Fatalf("expected 0, got %d", got)
	}
}

func TestValidateDiskResizeSpecs(t *testing.T) {
	if err := ValidateDiskResizeSpecs(nil, ""); err != nil {
		t.Fatalf("unexpected error for empty specs: %v", err)
	}
	if err := ValidateDiskResizeSpecs([]DiskResizeSpec{
		{DiskIndex: 0, SizeGiB: 250},
		{DiskIndex: 1, SizeBytes: 100 << 30, Mode: DiskResizeModeKeep},
	}, DiskResizeModeAuto); err != nil {
		t.Fatalf("unexpected error for valid specs: %v", err)
	}
	if err := ValidateDiskResizeSpecs([]DiskResizeSpec{{DiskIndex: -1, SizeGiB: 10}}, ""); err == nil {
		t.Fatal("expected error for negative disk_index")
	}
	if err := ValidateDiskResizeSpecs([]DiskResizeSpec{{DiskIndex: 0, SizeGiB: 10}, {DiskIndex: 0, SizeGiB: 20}}, ""); err == nil {
		t.Fatal("expected error for duplicate disk_index")
	}
	if err := ValidateDiskResizeSpecs([]DiskResizeSpec{{DiskIndex: 0}}, ""); err == nil {
		t.Fatal("expected error for zero size")
	}
	if err := ValidateDiskResizeSpecs([]DiskResizeSpec{{DiskIndex: 0, SizeGiB: 10, Mode: "bad"}}, ""); err == nil {
		t.Fatal("expected error for invalid per-disk mode")
	}
	if err := ValidateDiskResizeSpecs(nil, "bad"); err == nil {
		t.Fatal("expected error for invalid default mode")
	}
}
