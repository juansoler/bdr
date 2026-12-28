package rescue

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// CloneCLIOptions configura la ejecución directa de `bdr-agent clone`.
type CloneCLIOptions struct {
	SourcePath        string
	TargetPath        string
	Mode              CloneMode
	AllowSourceShrink bool
	NoVerify          bool
	Yes               bool
	In                io.Reader
	Out               io.Writer
}

// RunClone ejecuta el clonado disco-a-disco desde CLI (`bdr-agent clone`).
func RunClone(ctx context.Context, opts CloneCLIOptions) error {
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.SourcePath == "" || opts.TargetPath == "" {
		return fmt.Errorf("missing --source or --target")
	}
	if opts.Mode == "" {
		opts.Mode = CloneModeProportional
	}

	candidates, err := DiscoverCandidateDisks()
	if err != nil {
		return err
	}
	var target CandidateDisk
	found := false
	for _, c := range candidates {
		if c.Path == opts.TargetPath {
			target = c
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("target disk %s not found among detected disks", opts.TargetPath)
	}
	if !target.Usable() {
		return fmt.Errorf("target disk %s cannot be used (%s)", target.Path, target.BlockedReason)
	}

	layout, err := InspectDiskLayout(ctx, opts.SourcePath)
	if err != nil {
		return err
	}
	plan, err := BuildClonePlan(layout, target, opts.Mode, nil)
	if err != nil {
		return err
	}

	printClonePlanPreview(opts.Out, plan)

	reader := bufio.NewReader(opts.In)
	allowShrink := opts.AllowSourceShrink
	if plan.RequiresSourceShrink && !allowShrink {
		if opts.Yes {
			return fmt.Errorf("plan requires shrinking NTFS on source disk %s; pass --allow-source-shrink to confirm", layout.Path)
		}
		if !confirmSourceShrink(reader, opts.Out, layout.Path) {
			return fmt.Errorf("operation cancelled by the operator")
		}
		allowShrink = true
	}

	if !opts.Yes {
		if !confirmDestructiveClone(reader, opts.Out, plan) {
			return fmt.Errorf("operation cancelled by the operator")
		}
	}

	_, err = runCloneWithProgress(ctx, opts.In, opts.Out, plan, opts.NoVerify, allowShrink)
	return err
}

// interactiveDiskClone lanza el asistente guiado de clonado disco-a-disco
// desde el menú principal de `bdr-agent rescue`.
func interactiveDiskClone(ctx context.Context, reader *bufio.Reader, out io.Writer, noVerify bool) (rebooted bool, err error) {
	candidates, err := DiscoverCandidateDisks()
	if err != nil {
		return false, err
	}
	if len(candidates) < 2 {
		return false, fmt.Errorf("at least 2 physical disks are required to clone (detected: %d)", len(candidates))
	}

	fmt.Fprintln(out, "\n  ── Physical Disks Detected ──")
	var usableCount int
	for _, c := range candidates {
		status := "AVAILABLE"
		if !c.Usable() {
			status = "PROTECTED (" + c.BlockedReason + ")"
		} else {
			usableCount++
		}
		fmt.Fprintf(out, "    • %-14s  %-10s  %-26s  [%s]\n",
			c.Path, humanBytes(c.SizeBytes), orStr(c.Model, "Local disk"), status)
	}
	if usableCount == 0 {
		return false, fmt.Errorf("no free target disk available to write to")
	}

	// 1. Elegir disco origen (Disco A).
	fmt.Fprintln(out, "\n  Select the SOURCE disk (Disk A — will be read from):")
	for i, c := range candidates {
		fmt.Fprintf(out, "    [%d] %s (%s · %s)\n", i+1, c.Path, humanBytes(c.SizeBytes), orStr(c.Model, "Local disk"))
	}
	srcIdx, ok := promptChoiceIndex(reader, out, fmt.Sprintf("  Source disk [1-%d]: ", len(candidates)), len(candidates), 0)
	if !ok {
		return false, fmt.Errorf("clone cancelled")
	}
	srcDisk := candidates[srcIdx]

	fmt.Fprintf(out, "  Inspecting partition layout of %s...\n", srcDisk.Path)
	layout, err := InspectDiskLayout(ctx, srcDisk.Path)
	if err != nil {
		return false, err
	}
	printSourceLayout(out, layout)

	// 2. Elegir disco destino (Disco B).
	var targets []CandidateDisk
	for _, c := range candidates {
		if c.Path == srcDisk.Path || !c.Usable() {
			continue
		}
		targets = append(targets, c)
	}
	if len(targets) == 0 {
		return false, fmt.Errorf("no usable target disk available other than %s", srcDisk.Path)
	}
	fmt.Fprintln(out, "\n  Select the TARGET disk (Disk B — WILL BE COMPLETELY OVERWRITTEN):")
	for i, c := range targets {
		fmt.Fprintf(out, "    [%d] %s (%s · %s)\n", i+1, c.Path, humanBytes(c.SizeBytes), orStr(c.Model, "Local disk"))
	}
	dstIdx, ok := promptChoiceIndex(reader, out, fmt.Sprintf("  Target disk [1-%d]: ", len(targets)), len(targets), 0)
	if !ok {
		return false, fmt.Errorf("clone cancelled")
	}
	target := targets[dstIdx]

	// 3. Elegir modo de dimensionado.
	mode, customSizes, err := promptCloneSizingMode(reader, out, layout, target)
	if err != nil {
		return false, err
	}
	plan, err := BuildClonePlan(layout, target, mode, customSizes)
	if err != nil {
		return false, err
	}

	printClonePlanPreview(out, plan)

	allowShrink := false
	if plan.RequiresSourceShrink {
		if !confirmSourceShrink(reader, out, layout.Path) {
			return false, fmt.Errorf("clone cancelled by the operator")
		}
		allowShrink = true
	}

	if !confirmDestructiveClone(reader, out, plan) {
		return false, fmt.Errorf("clone cancelled by the operator")
	}

	_, err = runCloneWithProgress(ctx, os.Stdin, out, plan, noVerify, allowShrink)
	if err != nil {
		return false, err
	}

	if runtime.GOOS == "linux" {
		choice := promptLine(reader, out, "\n  Reboot the machine now? [y/N]: ")
		c := strings.ToLower(strings.TrimSpace(choice))
		if c == "s" || c == "si" || c == "y" || c == "yes" {
			fmt.Fprintln(out, "  Rebooting the system...")
			_ = exec.Command("sync").Run()
			_ = exec.Command("reboot").Run()
			return true, nil
		}
	}
	return false, nil
}

func promptCloneSizingMode(reader *bufio.Reader, out io.Writer, layout DiskLayout, target CandidateDisk) (CloneMode, map[int]int64, error) {
	fmt.Fprintf(out, "\n  Size comparison: Source %s  →  Target %s\n",
		humanBytes(layout.SizeBytes), humanBytes(target.SizeBytes))

	switch {
	case target.SizeBytes == layout.SizeBytes:
		fmt.Fprintln(out, "    [1] Keep exact partition layout 1:1 (Recommended)")
		fmt.Fprintln(out, "    [2] Adjust partition sizes manually")
		ans := strings.TrimSpace(promptLine(reader, out, "  Sizing mode [1]: "))
		if ans == "" || ans == "1" {
			return CloneModeKeep, nil, nil
		}
		if ans == "2" {
			custom, err := promptCustomPartitionSizes(reader, out, layout, target)
			return CloneModeCustom, custom, err
		}
		return "", nil, fmt.Errorf("invalid sizing mode")

	case target.SizeBytes > layout.SizeBytes:
		fmt.Fprintln(out, "    [1] Proportional resize (Recommended)")
		fmt.Fprintln(out, "    [2] Expand last OS/data partition only")
		fmt.Fprintln(out, "    [3] Keep exact partition sizes (leave extra space unallocated)")
		fmt.Fprintln(out, "    [4] Adjust partition sizes manually")
		ans := strings.TrimSpace(promptLine(reader, out, "  Sizing mode [1]: "))
		switch ans {
		case "", "1":
			return CloneModeProportional, nil, nil
		case "2":
			return CloneModeExpandLast, nil, nil
		case "3":
			return CloneModeKeep, nil, nil
		case "4":
			custom, err := promptCustomPartitionSizes(reader, out, layout, target)
			return CloneModeCustom, custom, err
		default:
			return "", nil, fmt.Errorf("invalid sizing mode")
		}

	default:
		_, keepErr := BuildClonePlan(layout, target, CloneModeKeep, nil)
		fmt.Fprintln(out, "    [1] Proportional shrink (Recommended)")
		nextOpt := 2
		keepOpt := ""
		if keepErr == nil {
			keepOpt = strconv.Itoa(nextOpt)
			fmt.Fprintf(out, "    [%s] Keep exact partition sizes (all partitions fit)\n", keepOpt)
			nextOpt++
		}
		customOpt := strconv.Itoa(nextOpt)
		fmt.Fprintf(out, "    [%s] Adjust partition sizes manually\n", customOpt)
		ans := strings.TrimSpace(promptLine(reader, out, "  Sizing mode [1]: "))
		switch {
		case ans == "" || ans == "1":
			return CloneModeProportional, nil, nil
		case keepOpt != "" && ans == keepOpt:
			return CloneModeKeep, nil, nil
		case ans == customOpt:
			custom, err := promptCustomPartitionSizes(reader, out, layout, target)
			return CloneModeCustom, custom, err
		default:
			return "", nil, fmt.Errorf("invalid sizing mode")
		}
	}
}

func promptCustomPartitionSizes(reader *bufio.Reader, out io.Writer, layout DiskLayout, target CandidateDisk) (map[int]int64, error) {
	custom := map[int]int64{}
	for {
		plan, err := BuildClonePlan(layout, target, CloneModeCustom, custom)
		if err != nil {
			fmt.Fprintf(out, "\n  [!] Current layout invalid: %v\n", err)
			return custom, err
		}
		fmt.Fprintln(out, "\n  ── Custom Partition Sizes ──")
		fmt.Fprintf(out, "  Target usable: %s  |  Unallocated: %s\n",
			humanBytes(plan.UsableEnd-plan.UsableStart), humanBytes(plan.UnallocatedBytes))
		for _, pp := range plan.Partitions {
			p := pp.Source
			minStr := "fixed"
			if p.Resizable {
				minStr = "min " + humanBytes(minSizeForPartition(p))
			}
			fmt.Fprintf(out, "    #%d  %-10s  %-8s  orig %-10s  →  plan %-10s  (%s)\n",
				p.Number, orStr(p.Role, "data"), orStr(p.FSType, "-"),
				humanBytes(p.SizeBytes), humanBytes(pp.TargetSize), minStr)
		}
		sel := strings.TrimSpace(promptLine(reader, out, "\n  Enter partition # to resize (or press Enter / 'done' to continue): "))
		if sel == "" || strings.EqualFold(sel, "done") {
			return custom, nil
		}
		partNum, err := strconv.Atoi(sel)
		if err != nil {
			fmt.Fprintln(out, "  [!] Invalid partition number.")
			continue
		}
		var chosen *PlannedPartition
		for i := range plan.Partitions {
			if plan.Partitions[i].Source.Number == partNum {
				chosen = &plan.Partitions[i]
				break
			}
		}
		if chosen == nil {
			fmt.Fprintf(out, "  [!] Partition #%d not found.\n", partNum)
			continue
		}
		if !chosen.Source.Resizable {
			fmt.Fprintf(out, "  [!] Partition #%d (%s/%s) is fixed and cannot be resized.\n",
				partNum, chosen.Source.Role, chosen.Source.FSType)
			continue
		}
		maxForPart := chosen.TargetSize + plan.UnallocatedBytes
		rawSz := promptLine(reader, out, fmt.Sprintf("  New size for #%d (e.g. 120G, 500M, 50%%, max, orig): ", partNum))
		sz, err := ParseSizeInput(rawSz, chosen.Source.SizeBytes, maxForPart)
		if err != nil {
			fmt.Fprintf(out, "  [!] %v\n", err)
			continue
		}
		minSz := minSizeForPartition(chosen.Source)
		if sz < minSz {
			fmt.Fprintf(out, "  [!] %s is below minimum %s.\n", humanBytes(sz), humanBytes(minSz))
			continue
		}
		if sz > maxForPart {
			fmt.Fprintf(out, "  [!] %s exceeds maximum available %s.\n", humanBytes(sz), humanBytes(maxForPart))
			continue
		}
		custom[partNum] = sz
	}
}

func printSourceLayout(out io.Writer, layout DiskLayout) {
	fmt.Fprintf(out, "\n  Source %s (%s · %s · %d partitions):\n",
		layout.Path, humanBytes(layout.SizeBytes), strings.ToUpper(layout.Table), len(layout.Partitions))
	if len(layout.Partitions) == 0 {
		fmt.Fprintln(out, "    (no partitions — raw disk)")
		return
	}
	fmt.Fprintf(out, "    %-3s  %-14s  %-9s  %-8s  %-10s  %-10s  %s\n",
		"#", "Device", "Role", "FS", "Size", "Used/Min", "Resizable")
	for _, p := range layout.Partitions {
		usedMin := "-"
		if p.MinBytes > 0 {
			usedMin = humanBytes(p.MinBytes)
		} else if p.UsedBytes > 0 {
			usedMin = humanBytes(p.UsedBytes)
		}
		resz := "no"
		if p.Resizable {
			resz = "yes"
			if p.Shrinkable {
				resz = "grow/shrink"
			} else {
				resz = "grow only"
			}
		}
		fmt.Fprintf(out, "    %-3d  %-14s  %-9s  %-8s  %-10s  %-10s  %s\n",
			p.Number, p.Path, orStr(p.Role, "data"), orStr(p.FSType, "-"),
			humanBytes(p.SizeBytes), usedMin, resz)
	}
}

func printClonePlanPreview(out io.Writer, plan *ClonePlan) {
	fmt.Fprintln(out, "\n  ── Clone Plan Preview ──")
	fmt.Fprintf(out, "  Source (Disk A) : %s (%s · %s)\n", plan.Source.Path, humanBytes(plan.Source.SizeBytes), strings.ToUpper(plan.Source.Table))
	fmt.Fprintf(out, "  Target (Disk B) : %s (%s)\n", plan.Target.Path, humanBytes(plan.Target.SizeBytes))
	modeDesc := string(plan.Mode)
	if plan.RawWholeDisk {
		modeDesc += " (bit-for-bit raw copy)"
	}
	fmt.Fprintf(out, "  Mode            : %s\n", modeDesc)
	if len(plan.Partitions) > 0 {
		fmt.Fprintf(out, "  Unallocated     : %s\n", humanBytes(plan.UnallocatedBytes))
		fmt.Fprintf(out, "\n    %-3s  %-9s  %-8s  %-10s  →  %-10s  %s\n",
			"#", "Role", "FS", "Before", "After", "Operation")
		for _, pp := range plan.Partitions {
			fmt.Fprintf(out, "    %-3d  %-9s  %-8s  %-10s  →  %-10s  %s\n",
				pp.Source.Number, orStr(pp.Source.Role, "data"), orStr(pp.Source.FSType, "-"),
				humanBytes(pp.Source.SizeBytes), humanBytes(pp.TargetSize), pp.Op)
		}
	}
	for _, w := range plan.Warnings {
		fmt.Fprintf(out, "\n  [!] %s\n", w)
	}
}

func confirmSourceShrink(reader *bufio.Reader, out io.Writer, srcPath string) bool {
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  [WARNING] This plan shrinks an NTFS partition on the SOURCE disk ("+srcPath+").")
	fmt.Fprintln(out, "            The NTFS filesystem on Disk A will be modified BEFORE copying.")
	ans := strings.ToLower(strings.TrimSpace(promptLine(reader, out, "  Type 'yes' to allow shrinking the source NTFS partition: ")))
	return ans == "yes" || ans == "y" || ans == "si" || ans == "s"
}

func confirmDestructiveClone(reader *bufio.Reader, out io.Writer, plan *ClonePlan) bool {
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  ╔══════════════════════════════════════════════════════════════════╗")
	fmt.Fprintln(out, "  ║  WARNING: DESTRUCTIVE OPERATION                                  ║")
	fmt.Fprintln(out, "  ║  Disk B will be COMPLETELY OVERWRITTEN:                          ║")
	fmt.Fprintf(out, "  ║    %-16s  ──►  %-39s ║\n", plan.Source.Path, plan.Target.Path)
	fmt.Fprintln(out, "  ╚══════════════════════════════════════════════════════════════════╝")
	ans := strings.TrimSpace(promptLine(reader, out, "\n  Type CLONE in uppercase to begin (or press Enter to cancel): "))
	return ans == "CLONE"
}

func runCloneWithProgress(ctx context.Context, in io.Reader, out io.Writer, plan *ClonePlan, noVerify, allowSourceShrink bool) (time.Duration, error) {
	fmt.Fprintln(out)
	if !noVerify {
		fmt.Fprintln(out, "  [i] SHA-256 verification enabled: press ESC to skip it.")
	}
	skipWatcher, stopSkipWatcher := startSkipKeyWatcher(in)
	defer stopSkipWatcher()

	var verifySkipped atomic.Bool
	skipAnnounced := false
	start := time.Now()
	lastPrint := time.Time{}
	lastPhase := ""

	err := ExecuteClonePlan(ctx, plan, CloneExecOptions{
		Verify:            !noVerify,
		SkipVerify:        skipWatcher.Requested,
		VerifySkipped:     func(int) { verifySkipped.Store(true) },
		AllowSourceShrink: allowSourceShrink,
		FixBoot:           runtime.GOOS == "linux",
		Progress: func(p CloneProgress) {
			if !noVerify && !skipAnnounced && skipWatcher.Requested() {
				skipAnnounced = true
				fmt.Fprintln(out)
				fmt.Fprintln(out, "  [!] ESC: SHA-256 verification will be skipped.")
			}
			now := time.Now()
			if p.Phase != lastPhase {
				if lastPhase != "" {
					fmt.Fprintln(out)
				}
				lastPhase = p.Phase
			}
			if now.Sub(lastPrint) < 250*time.Millisecond && p.BytesDone < p.BytesTotal {
				return
			}
			lastPrint = now
			renderCloneProgress(out, p, now.Sub(start))
		},
		Warn: func(msg string) {
			fmt.Fprintf(out, "\n  [!] %s\n", msg)
		},
	})
	stopSkipWatcher()
	fmt.Fprintln(out)
	dur := time.Since(start)
	if err != nil {
		return dur, err
	}

	fmt.Fprintln(out, "  ════════════════════════════════════════════════════════════════════")
	switch {
	case noVerify:
		fmt.Fprintf(out, "  ✓ CLONE COMPLETED IN %s (SHA-256 verification disabled)\n", dur.Round(time.Second))
	case verifySkipped.Load():
		fmt.Fprintf(out, "  ✓ CLONE COMPLETED IN %s (SHA-256 verification skipped by the operator)\n", dur.Round(time.Second))
	default:
		fmt.Fprintf(out, "  ✓ CLONE COMPLETED AND VERIFIED IN %s\n", dur.Round(time.Second))
	}
	fmt.Fprintln(out, "  [!] Disconnect either Disk A or Disk B before booting to avoid duplicate UUIDs.")
	fmt.Fprintln(out, "  ════════════════════════════════════════════════════════════════════")
	return dur, nil
}

func renderCloneProgress(out io.Writer, p CloneProgress, elapsed time.Duration) {
	prefix := "Disk"
	if p.PartNumber > 0 {
		prefix = fmt.Sprintf("Part #%d", p.PartNumber)
		if p.PartLabel != "" {
			prefix += " (" + p.PartLabel + ")"
		}
	}
	switch p.Phase {
	case "cloning":
		pct := 0.0
		if p.BytesTotal > 0 {
			pct = float64(p.BytesDone) * 100 / float64(p.BytesTotal)
		}
		speed := ""
		if secs := elapsed.Seconds(); secs > 0.5 && p.BytesDone > 0 {
			speed = fmt.Sprintf(" · %.1f MiB/s", (float64(p.BytesDone)/(1<<20))/secs)
		}
		fmt.Fprintf(out, "\r  [%s] Cloning %5.1f%% (%s / %s)%s   ",
			prefix, pct, humanBytes(p.BytesDone), humanBytes(p.BytesTotal), speed)
	case "verifying":
		pct := 0.0
		if p.BytesTotal > 0 {
			pct = float64(p.BytesDone) * 100 / float64(p.BytesTotal)
		}
		fmt.Fprintf(out, "\r  [%s] Verifying SHA-256 %5.1f%% (%s / %s)   ",
			prefix, pct, humanBytes(p.BytesDone), humanBytes(p.BytesTotal))
	case "table":
		fmt.Fprintf(out, "\r  [Target %s] Recreating partition table...                ", p.PartLabel)
	case "growing":
		fmt.Fprintf(out, "\r  [%s] Expanding filesystem to fill partition...          ", prefix)
	case "copying-files":
		fmt.Fprintf(out, "\r  [%s] Formatting & copying files (file-level shrink)...  ", prefix)
	case "shrinking":
		fmt.Fprintf(out, "\r  [%s] Shrinking NTFS partition on source disk...         ", prefix)
	case "bootfix":
		fmt.Fprintf(out, "\r  [%s] Adjusting UEFI boot entries...                     ", prefix)
	}
}

func promptChoiceIndex(reader *bufio.Reader, out io.Writer, label string, count, defaultIdx int) (int, bool) {
	ans := strings.TrimSpace(promptLine(reader, out, label))
	if ans == "" && defaultIdx >= 1 && defaultIdx <= count {
		return defaultIdx - 1, true
	}
	v, err := strconv.Atoi(ans)
	if err != nil || v < 1 || v > count {
		fmt.Fprintln(out, "  [!] Invalid selection.")
		return -1, false
	}
	return v - 1, true
}
