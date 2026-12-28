package diskresize

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// RestoreOptions configura una restauración de disco con redimensionado.
type RestoreOptions struct {
	CoW             *CoWBlockDevice
	TargetPath      string
	TargetSizeBytes int64
	Mode            CloneMode
	CustomSizes     map[int]int64
	Verify          bool
	SkipVerify      func() bool
	VerifySkipped   func(partNum int)
	FixBoot         bool
	PostBootFix     func(ctx context.Context, devPath string, disk pkgimg.Disk, warn func(string))
	Progress        func(CloneProgress)
	Warn            func(string)
}

// RestoreDiskWithResize monta el dispositivo virtual CoW vía NBD, inspecciona
// sus particiones, calcula el plan de redimensionado y lo ejecuta sobre
// TargetPath (un dispositivo de bloque o un fichero regular de staging).
func RestoreDiskWithResize(ctx context.Context, opts RestoreOptions) (*ClonePlan, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("disk resize restore requires Linux (current OS: %s)", runtime.GOOS)
	}
	if opts.CoW == nil {
		return nil, fmt.Errorf("CoW block device is required")
	}
	if opts.TargetPath == "" {
		return nil, fmt.Errorf("target path is required")
	}
	if opts.TargetSizeBytes <= 0 {
		return nil, fmt.Errorf("target size must be positive")
	}

	warn := opts.Warn
	if warn == nil {
		warn = func(string) {}
	}

	srcDev, cleanupNBD, err := AttachNBD(ctx, opts.CoW)
	if err != nil {
		return nil, fmt.Errorf("attach virtual backup disk via NBD: %w", err)
	}
	defer cleanupNBD()

	effectiveTarget := opts.TargetPath
	if st, serr := os.Stat(opts.TargetPath); serr == nil && st.Mode().IsRegular() {
		loopOut, lerr := exec.CommandContext(ctx, "losetup", "--find", "--show", "--partscan", opts.TargetPath).Output()
		if lerr != nil {
			return nil, fmt.Errorf("attach staging image %s with losetup: %w", opts.TargetPath, lerr)
		}
		loopDev := strings.TrimSpace(string(loopOut))
		defer func() {
			_ = exec.Command("losetup", "-d", loopDev).Run()
		}()
		effectiveTarget = loopDev
	}

	layout, err := InspectDiskLayout(ctx, srcDev)
	if err != nil {
		return nil, fmt.Errorf("inspect backup disk layout: %w", err)
	}
	if layout.SizeBytes <= 0 {
		layout.SizeBytes = opts.CoW.Size()
	}

	mode := opts.Mode
	if mode == "" {
		mode = CloneModeAuto
	}
	plan, err := BuildClonePlan(layout, TargetDisk{
		Path:      effectiveTarget,
		SizeBytes: opts.TargetSizeBytes,
	}, mode, opts.CustomSizes)
	if err != nil {
		return nil, fmt.Errorf("cannot adapt disk to %s: %w (supported filesystems: NTFS, ext2/3/4, XFS, btrfs; encrypted/LVM/ZFS/RAID volumes cannot be shrunk automatically)",
			humanBytes(opts.TargetSizeBytes), err)
	}

	for _, w := range plan.Warnings {
		warn(w)
	}

	if err := ExecuteClonePlan(ctx, plan, CloneExecOptions{
		Verify:            opts.Verify,
		SkipVerify:        opts.SkipVerify,
		VerifySkipped:     opts.VerifySkipped,
		AllowSourceShrink: true,
		FixBoot:           opts.FixBoot,
		PostBootFix:       opts.PostBootFix,
		Progress:          opts.Progress,
		Warn:              warn,
	}); err != nil {
		return plan, err
	}
	return plan, nil
}
