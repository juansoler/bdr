package diskresize

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// CloneProgress informa del progreso del clonado/redimensionado disco-a-disco.
type CloneProgress struct {
	Phase      string // "cloning" | "verifying" | "table" | "growing" | "copying-files" | "shrinking" | "bootfix"
	PartNumber int    // 0 para disco completo
	PartLabel  string
	BytesDone  int64
	BytesTotal int64
}

// CloneExecOptions configura la ejecución de un ClonePlan.
type CloneExecOptions struct {
	Verify            bool
	SkipVerify        func() bool
	VerifySkipped     func(partNum int)
	AllowSourceShrink bool
	FixBoot           bool
	PostBootFix       func(ctx context.Context, devPath string, disk pkgimg.Disk, warn func(string))
	Progress          func(CloneProgress)
	Warn              func(string)
}

type lsblkCloneNode struct {
	Name      string           `json:"name"`
	Size      json.Number      `json:"size"`
	Type      string           `json:"type"`
	PTType    string           `json:"pttype"`
	PTUUID    string           `json:"ptuuid"`
	Model     string           `json:"model"`
	Serial    string           `json:"serial"`
	LogSec    json.Number      `json:"log-sec"`
	PartN     json.Number      `json:"partn"`
	PartType  string           `json:"parttype"`
	PartUUID  string           `json:"partuuid"`
	PartLabel string           `json:"partlabel"`
	PartFlags string           `json:"partflags"`
	FSType    string           `json:"fstype"`
	Label     string           `json:"label"`
	UUID      string           `json:"uuid"`
	Start     json.Number      `json:"start"`
	Children  []lsblkCloneNode `json:"children"`
}

func readIntFile(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v
}

// InspectDiskLayout lee la tabla de particiones y el uso de cada partición
// redimensionable en un disco físico o NBD Linux (solo lectura).
func InspectDiskLayout(ctx context.Context, devPath string) (DiskLayout, error) {
	if runtime.GOOS != "linux" {
		return DiskLayout{}, fmt.Errorf("disk inspection requires Linux (current OS: %s)", runtime.GOOS)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	out, err := exec.CommandContext(cmdCtx, "lsblk", "-b", "-J", "-o",
		"NAME,SIZE,TYPE,PTTYPE,PTUUID,MODEL,SERIAL,LOG-SEC,PARTN,PARTTYPE,PARTUUID,PARTLABEL,PARTFLAGS,FSTYPE,LABEL,UUID,START",
		devPath).Output()
	if err != nil {
		out, err = exec.CommandContext(cmdCtx, "lsblk", "-b", "-J", "-o",
			"NAME,SIZE,TYPE,PTTYPE,PTUUID,MODEL,SERIAL,LOG-SEC,PARTTYPE,PARTUUID,PARTLABEL,FSTYPE,LABEL,UUID",
			devPath).Output()
	}
	if err != nil {
		return DiskLayout{}, fmt.Errorf("inspect %s with lsblk: %w", devPath, err)
	}

	var parsed struct {
		Blockdevices []lsblkCloneNode `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return DiskLayout{}, fmt.Errorf("parse lsblk output for %s: %w", devPath, err)
	}
	if len(parsed.Blockdevices) == 0 {
		return DiskLayout{}, fmt.Errorf("lsblk returned no block device for %s", devPath)
	}
	d := parsed.Blockdevices[0]
	sz, _ := d.Size.Int64()
	secSz, _ := d.LogSec.Int64()
	if secSz <= 0 {
		secSz = 512
	}
	table := strings.ToLower(strings.TrimSpace(d.PTType))
	if table == "" {
		table = "raw"
	}
	layout := DiskLayout{
		Path:       devPath,
		Name:       d.Name,
		Model:      strings.TrimSpace(d.Model),
		Table:      table,
		DiskID:     strings.TrimSpace(d.PTUUID),
		SectorSize: secSz,
		SizeBytes:  sz,
	}

	for i, c := range d.Children {
		if c.Type != "part" && c.Type != "" {
			continue
		}
		pNum, _ := c.PartN.Int64()
		if pNum <= 0 {
			pNum = inferPartNumber(c.Name, i+1)
		}
		pSize, _ := c.Size.Int64()
		startSec, _ := c.Start.Int64()
		if startSec <= 0 {
			startSec = readIntFile(filepath.Join("/sys/block", d.Name, c.Name, "start"))
		}
		pFlags := strings.ToLower(strings.TrimSpace(c.PartFlags))
		bootable := strings.Contains(pFlags, "0x80") || strings.Contains(pFlags, "0x4") || strings.Contains(pFlags, "boot")

		info := PartitionInfo{
			Number:     int(pNum),
			Name:       c.Name,
			Path:       "/dev/" + c.Name,
			StartBytes: startSec * secSz,
			SizeBytes:  pSize,
			PartType:   strings.TrimSpace(c.PartType),
			PartUUID:   strings.TrimSpace(c.PartUUID),
			PartLabel:  strings.TrimSpace(c.PartLabel),
			Bootable:   bootable,
			FSType:     strings.TrimSpace(c.FSType),
			FSLabel:    strings.TrimSpace(c.Label),
			FSUUID:     strings.TrimSpace(c.UUID),
		}
		probePartitionUsage(ctx, &info)
		info.Role, info.Resizable, info.Shrinkable = ClassifyPartition(info)
		layout.Partitions = append(layout.Partitions, info)
	}
	return layout, nil
}

func inferPartNumber(name string, fallback int) int64 {
	i := len(name)
	for i > 0 && name[i-1] >= '0' && name[i-1] <= '9' {
		i--
	}
	if i < len(name) {
		if v, err := strconv.ParseInt(name[i:], 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return int64(fallback)
}

func probePartitionUsage(ctx context.Context, info *PartitionInfo) {
	fs := strings.ToLower(strings.TrimSpace(info.FSType))
	switch fs {
	case "ntfs":
		if _, err := exec.LookPath("ntfsresize"); err != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, _ := exec.CommandContext(cctx, "ntfsresize", "--info", "--force", "--no-action", info.Path).CombinedOutput()
		if minBytes, ok := ParseNTFSResizeMin(string(out)); ok {
			info.UsedBytes = minBytes
			info.MinBytes = minBytes + (64 << 20)
		}
	case "ext2", "ext3", "ext4":
		if _, err := exec.LookPath("dumpe2fs"); err != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, "dumpe2fs", "-h", info.Path).CombinedOutput()
		if err == nil {
			if used, ok := ParseDumpe2fsUsed(string(out)); ok {
				info.UsedBytes = used
				info.MinBytes = used + used/10 + (64 << 20)
			}
		}
	case "xfs", "btrfs", "vfat":
		if used, ok := probeMountedUsedBytes(ctx, info.Path); ok {
			info.UsedBytes = used
			info.MinBytes = used + used/10 + (64 << 20)
		}
	}
}

var ntfsResizeMinRe = regexp.MustCompile(`(?i)you might resize at\s+(\d+)\s+bytes`)

// ParseNTFSResizeMin extrae el tamaño mínimo seguro en bytes de `ntfsresize --info`.
func ParseNTFSResizeMin(out string) (int64, bool) {
	m := ntfsResizeMinRe.FindStringSubmatch(out)
	if len(m) < 2 {
		return 0, false
	}
	v, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// ParseDumpe2fsUsed extrae los bytes usados de la salida de `dumpe2fs -h`.
func ParseDumpe2fsUsed(out string) (int64, bool) {
	var blockCount, freeBlocks, blockSize int64
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "block count":
			blockCount, _ = strconv.ParseInt(v, 10, 64)
		case "free blocks":
			freeBlocks, _ = strconv.ParseInt(v, 10, 64)
		case "block size":
			blockSize, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	if blockCount <= 0 || blockSize <= 0 || freeBlocks < 0 || freeBlocks > blockCount {
		return 0, false
	}
	return (blockCount - freeBlocks) * blockSize, true
}

func probeMountedUsedBytes(ctx context.Context, partPath string) (int64, bool) {
	mnt, err := os.MkdirTemp("", "bdr-probe-")
	if err != nil {
		return 0, false
	}
	defer os.RemoveAll(mnt)
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := exec.CommandContext(cctx, "mount", "-o", "ro", partPath, mnt).Run(); err != nil {
		return 0, false
	}
	defer exec.Command("umount", mnt).Run()
	out, err := exec.CommandContext(cctx, "df", "-B1", mnt).Output()
	if err != nil {
		return 0, false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return 0, false
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0, false
	}
	used, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || used < 0 {
		return 0, false
	}
	return used, true
}

// ExecuteClonePlan ejecuta un ClonePlan validado sobre los dispositivos reales
// (o ficheros regulares en pruebas unitarias).
func ExecuteClonePlan(ctx context.Context, plan *ClonePlan, opts CloneExecOptions) error {
	if plan == nil {
		return fmt.Errorf("clone plan is nil")
	}
	if plan.RequiresSourceShrink && !opts.AllowSourceShrink {
		return fmt.Errorf("plan requires shrinking an NTFS partition on the source disk, but AllowSourceShrink is false")
	}
	warn := opts.Warn
	if warn == nil {
		warn = func(string) {}
	}
	emit := func(p CloneProgress) {
		if opts.Progress != nil {
			opts.Progress(p)
		}
	}

	if plan.RawWholeDisk {
		if err := executeRawClone(ctx, plan.Source.Path, plan.Target.Path, plan.Source.SizeBytes, 0, "", opts, emit, warn); err != nil {
			return err
		}
		if runtime.GOOS == "linux" {
			if strings.EqualFold(plan.Source.Table, "gpt") && plan.Target.SizeBytes > plan.Source.SizeBytes {
				if _, err := exec.LookPath("sgdisk"); err == nil {
					if out, err := runCloneCmd(ctx, 20*time.Second, "sgdisk", "-e", plan.Target.Path); err != nil {
						warn(fmt.Sprintf("sgdisk -e on %s: %v (%s)", plan.Target.Path, err, out))
					}
				}
			}
			rereadPartitionTable(ctx, plan.Target.Path)
			if opts.FixBoot && opts.PostBootFix != nil {
				postCloneBootFix(ctx, plan, opts.PostBootFix, emit, warn)
			}
		}
		return nil
	}

	if runtime.GOOS != "linux" {
		return fmt.Errorf("partition-level cloning requires Linux (current OS: %s)", runtime.GOOS)
	}

	emit(CloneProgress{Phase: "table", PartLabel: plan.Target.Path})
	if err := wipeTargetSignatures(ctx, plan.Target.Path, warn); err != nil {
		return fmt.Errorf("wipe target signatures on %s: %w", plan.Target.Path, err)
	}
	if strings.EqualFold(plan.Source.Table, "dos") {
		if err := copyMBRBootCode(plan.Source.Path, plan.Target.Path, plan.Source.Partitions); err != nil {
			warn(fmt.Sprintf("could not copy MBR boot code: %v", err))
		}
	}
	if err := recreatePartitionTable(ctx, plan); err != nil {
		return err
	}
	rereadPartitionTable(ctx, plan.Target.Path)
	if err := waitForPartitionNodes(ctx, plan, 5*time.Second); err != nil {
		return err
	}

	for _, pp := range plan.Partitions {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dstPart := PartitionDevicePath(plan.Target.Path, pp.Source.Number)
		label := orStr(pp.Source.FSLabel, orStr(pp.Source.PartLabel, pp.Source.Role))

		switch pp.Op {
		case OpRawCopy:
			if err := executeRawClone(ctx, pp.Source.Path, dstPart, pp.Source.SizeBytes, pp.Source.Number, label, opts, emit, warn); err != nil {
				return fmt.Errorf("partition #%d (%s → %s): %w", pp.Source.Number, pp.Source.Path, dstPart, err)
			}
		case OpCopyAndGrow:
			if err := executeRawClone(ctx, pp.Source.Path, dstPart, pp.Source.SizeBytes, pp.Source.Number, label, opts, emit, warn); err != nil {
				return fmt.Errorf("partition #%d (%s → %s): %w", pp.Source.Number, pp.Source.Path, dstPart, err)
			}
			emit(CloneProgress{Phase: "growing", PartNumber: pp.Source.Number, PartLabel: label})
			if err := growFilesystem(ctx, dstPart, pp.Source.FSType, warn); err != nil {
				return fmt.Errorf("grow filesystem on partition #%d (%s): %w", pp.Source.Number, dstPart, err)
			}
		case OpShrinkFileCopy:
			emit(CloneProgress{Phase: "copying-files", PartNumber: pp.Source.Number, PartLabel: label})
			if err := shrinkViaFileCopy(ctx, pp.Source, dstPart); err != nil {
				return fmt.Errorf("file-copy shrink partition #%d (%s → %s): %w", pp.Source.Number, pp.Source.Path, dstPart, err)
			}
		case OpShrinkNTFS:
			emit(CloneProgress{Phase: "shrinking", PartNumber: pp.Source.Number, PartLabel: label})
			sizeStr := strconv.FormatInt(pp.TargetSize, 10)
			if out, err := runCloneCmd(ctx, 30*time.Minute, "ntfsresize", "-f", "-f", "-s", sizeStr, pp.Source.Path); err != nil {
				return fmt.Errorf("ntfsresize source partition #%d (%s): %w (%s)", pp.Source.Number, pp.Source.Path, err, out)
			}
			if err := executeRawClone(ctx, pp.Source.Path, dstPart, pp.TargetSize, pp.Source.Number, label, opts, emit, warn); err != nil {
				return fmt.Errorf("copy shrunk NTFS partition #%d (%s → %s): %w", pp.Source.Number, pp.Source.Path, dstPart, err)
			}
		}
	}

	_ = exec.Command("sync").Run()
	rereadPartitionTable(ctx, plan.Target.Path)
	if opts.FixBoot && opts.PostBootFix != nil {
		postCloneBootFix(ctx, plan, opts.PostBootFix, emit, warn)
	}
	return nil
}

func executeRawClone(
	ctx context.Context,
	srcPath, dstPath string,
	totalBytes int64,
	partNum int,
	partLabel string,
	opts CloneExecOptions,
	emit func(CloneProgress),
	warn func(string),
) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source %s: %w", srcPath, err)
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open target %s: %w", dstPath, err)
	}

	const chunkSize = 4 << 20
	buf := make([]byte, chunkSize)
	h := sha256.New()
	var done int64
	for done < totalBytes {
		if ctx.Err() != nil {
			_ = dst.Close()
			return ctx.Err()
		}
		toRead := totalBytes - done
		if toRead > chunkSize {
			toRead = chunkSize
		}
		nr, rerr := io.ReadFull(src, buf[:toRead])
		if nr > 0 {
			if _, werr := dst.Write(buf[:nr]); werr != nil {
				_ = dst.Close()
				return fmt.Errorf("write target %s at %d: %w", dstPath, done, werr)
			}
			_, _ = h.Write(buf[:nr])
			done += int64(nr)
			emit(CloneProgress{
				Phase:      "cloning",
				PartNumber: partNum,
				PartLabel:  partLabel,
				BytesDone:  done,
				BytesTotal: totalBytes,
			})
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				break
			}
			_ = dst.Close()
			return fmt.Errorf("read source %s at %d: %w", srcPath, done, rerr)
		}
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return fmt.Errorf("sync target %s: %w", dstPath, err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("close target %s: %w", dstPath, err)
	}

	if !opts.Verify {
		return nil
	}
	if opts.SkipVerify != nil && opts.SkipVerify() {
		warn(fmt.Sprintf("SHA-256 verification skipped by the operator for %s", dstPath))
		if opts.VerifySkipped != nil {
			opts.VerifySkipped(partNum)
		}
		return nil
	}

	expectedSHA := hex.EncodeToString(h.Sum(nil))
	vFile, err := os.Open(dstPath)
	if err != nil {
		return fmt.Errorf("re-open target %s for verification: %w", dstPath, err)
	}
	defer vFile.Close()

	vh := sha256.New()
	var vDone int64
	for vDone < done {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if opts.SkipVerify != nil && opts.SkipVerify() {
			warn(fmt.Sprintf("SHA-256 verification skipped by the operator for %s", dstPath))
			if opts.VerifySkipped != nil {
				opts.VerifySkipped(partNum)
			}
			return nil
		}
		toRead := done - vDone
		if toRead > chunkSize {
			toRead = chunkSize
		}
		nr, rerr := io.ReadFull(vFile, buf[:toRead])
		if nr > 0 {
			_, _ = vh.Write(buf[:nr])
			vDone += int64(nr)
			emit(CloneProgress{
				Phase:      "verifying",
				PartNumber: partNum,
				PartLabel:  partLabel,
				BytesDone:  vDone,
				BytesTotal: done,
			})
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				break
			}
			return fmt.Errorf("verify read %s at %d: %w", dstPath, vDone, rerr)
		}
	}
	gotSHA := hex.EncodeToString(vh.Sum(nil))
	if !strings.EqualFold(gotSHA, expectedSHA) {
		return fmt.Errorf("SHA-256 mismatch on %s: got %s, expected %s", dstPath, gotSHA, expectedSHA)
	}
	return nil
}

func wipeTargetSignatures(ctx context.Context, dev string, warn func(string)) error {
	if _, err := exec.LookPath("sgdisk"); err == nil {
		if out, err := runCloneCmd(ctx, 20*time.Second, "sgdisk", "--zap-all", dev); err != nil {
			warn(fmt.Sprintf("sgdisk --zap-all %s: %v (%s)", dev, err, out))
		}
	}
	f, err := os.OpenFile(dev, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	zeros := make([]byte, 2<<20)
	_, _ = f.WriteAt(zeros, 0)
	if st, err := f.Stat(); err == nil && st.Size() > int64(len(zeros)) {
		_, _ = f.WriteAt(zeros, st.Size()-int64(len(zeros)))
	}
	return f.Sync()
}

func copyMBRBootCode(srcPath, dstPath string, parts []PartitionInfo) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer dst.Close()

	boot := make([]byte, 446)
	if _, err := io.ReadFull(src, boot); err != nil {
		return err
	}
	if _, err := dst.WriteAt(boot, 0); err != nil {
		return err
	}
	var gapEnd int64 = 1 << 20
	for _, p := range parts {
		if p.StartBytes > 512 && p.StartBytes < gapEnd {
			gapEnd = p.StartBytes
		}
	}
	if gapEnd > 512 {
		gap := make([]byte, gapEnd-512)
		if nr, err := src.ReadAt(gap, 512); nr > 0 && (err == nil || errors.Is(err, io.EOF)) {
			_, _ = dst.WriteAt(gap[:nr], 512)
		}
	}
	return dst.Sync()
}

func recreatePartitionTable(ctx context.Context, plan *ClonePlan) error {
	secSz := plan.Source.SectorSize
	if secSz <= 0 {
		secSz = 512
	}
	table := strings.ToLower(strings.TrimSpace(plan.Source.Table))

	if table == "gpt" {
		args := []string{"--clear"}
		if plan.Source.DiskID != "" {
			args = append(args, "-U", plan.Source.DiskID)
		}
		for _, pp := range plan.Partitions {
			startSec := pp.TargetStart / secSz
			endSec := (pp.TargetStart+pp.TargetSize)/secSz - 1
			args = append(args, "-n", fmt.Sprintf("%d:%d:%d", pp.Source.Number, startSec, endSec))
			if pp.Source.PartType != "" {
				args = append(args, "-t", fmt.Sprintf("%d:%s", pp.Source.Number, pp.Source.PartType))
			}
			if pp.Source.PartUUID != "" {
				args = append(args, "-u", fmt.Sprintf("%d:%s", pp.Source.Number, pp.Source.PartUUID))
			}
			if pp.Source.PartLabel != "" {
				args = append(args, "-c", fmt.Sprintf("%d:%s", pp.Source.Number, pp.Source.PartLabel))
			}
			if pp.Source.Bootable {
				args = append(args, "-A", fmt.Sprintf("%d:set:2", pp.Source.Number))
			}
		}
		args = append(args, plan.Target.Path)
		if out, err := runCloneCmd(ctx, 30*time.Second, "sgdisk", args...); err != nil {
			return fmt.Errorf("create GPT table on %s: %w (%s)", plan.Target.Path, err, out)
		}
		return nil
	}

	var script strings.Builder
	script.WriteString("label: dos\n")
	if plan.Source.DiskID != "" {
		script.WriteString("label-id: " + plan.Source.DiskID + "\n")
	}
	script.WriteString("unit: sectors\n\n")
	for _, pp := range plan.Partitions {
		startSec := pp.TargetStart / secSz
		sizeSec := pp.TargetSize / secSz
		line := fmt.Sprintf("start=%d, size=%d", startSec, sizeSec)
		if pp.Source.PartType != "" {
			line += ", type=" + strings.TrimPrefix(pp.Source.PartType, "0x")
		}
		if pp.Source.Bootable {
			line += ", bootable"
		}
		script.WriteString(line + "\n")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "sfdisk", plan.Target.Path)
	cmd.Stdin = strings.NewReader(script.String())
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("create MBR table on %s with sfdisk: %w (%s)", plan.Target.Path, err, strings.TrimSpace(buf.String()))
	}
	return nil
}

func rereadPartitionTable(ctx context.Context, dev string) {
	if _, err := exec.LookPath("partprobe"); err == nil {
		_, _ = runCloneCmd(ctx, 15*time.Second, "partprobe", dev)
	} else if _, err := exec.LookPath("blockdev"); err == nil {
		_, _ = runCloneCmd(ctx, 15*time.Second, "blockdev", "--rereadpt", dev)
	}
}

func waitForPartitionNodes(ctx context.Context, plan *ClonePlan, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		allExist := true
		for _, pp := range plan.Partitions {
			p := PartitionDevicePath(plan.Target.Path, pp.Source.Number)
			if _, err := os.Stat(p); err != nil {
				allExist = false
				break
			}
		}
		if allExist {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for partition device nodes on %s", plan.Target.Path)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func growFilesystem(ctx context.Context, partPath, fsType string, warn func(string)) error {
	fs := strings.ToLower(strings.TrimSpace(fsType))
	switch fs {
	case "ext2", "ext3", "ext4":
		cctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		cmd := exec.CommandContext(cctx, "e2fsck", "-f", "-p", partPath)
		err := cmd.Run()
		cancel()
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) || (ee.ExitCode() != 1 && ee.ExitCode() != 2) {
				if out, yErr := runCloneCmd(ctx, 15*time.Minute, "e2fsck", "-f", "-y", partPath); yErr != nil {
					warn(fmt.Sprintf("e2fsck %s: %v (%s)", partPath, yErr, out))
				}
			}
		}
		if out, err := runCloneCmd(ctx, 15*time.Minute, "resize2fs", partPath); err != nil {
			return fmt.Errorf("resize2fs %s: %w (%s)", partPath, err, out)
		}
		return nil
	case "ntfs":
		if out, err := runCloneCmd(ctx, 30*time.Minute, "ntfsresize", "-f", "-f", partPath); err != nil {
			return fmt.Errorf("ntfsresize %s: %w (%s)", partPath, err, out)
		}
		return nil
	case "xfs":
		mnt, err := os.MkdirTemp("", "bdr-grow-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(mnt)
		if out, err := runCloneCmd(ctx, 20*time.Second, "mount", partPath, mnt); err != nil {
			return fmt.Errorf("mount %s: %w (%s)", partPath, err, out)
		}
		defer exec.Command("umount", mnt).Run()
		if out, err := runCloneCmd(ctx, 10*time.Minute, "xfs_growfs", mnt); err != nil {
			return fmt.Errorf("xfs_growfs %s: %w (%s)", mnt, err, out)
		}
		return nil
	case "btrfs":
		mnt, err := os.MkdirTemp("", "bdr-grow-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(mnt)
		if out, err := runCloneCmd(ctx, 20*time.Second, "mount", partPath, mnt); err != nil {
			return fmt.Errorf("mount %s: %w (%s)", partPath, err, out)
		}
		defer exec.Command("umount", mnt).Run()
		if out, err := runCloneCmd(ctx, 10*time.Minute, "btrfs", "filesystem", "resize", "max", mnt); err != nil {
			return fmt.Errorf("btrfs resize %s: %w (%s)", mnt, err, out)
		}
		return nil
	default:
		return nil
	}
}

func shrinkViaFileCopy(ctx context.Context, srcPart PartitionInfo, dstPart string) error {
	fs := strings.ToLower(strings.TrimSpace(srcPart.FSType))
	var mkfsArgs []string
	var mkfsCmd string
	switch fs {
	case "ext2", "ext3", "ext4":
		mkfsCmd = "mkfs." + fs
		mkfsArgs = []string{"-F"}
		if srcPart.FSUUID != "" {
			mkfsArgs = append(mkfsArgs, "-U", srcPart.FSUUID)
		}
		if srcPart.FSLabel != "" {
			mkfsArgs = append(mkfsArgs, "-L", srcPart.FSLabel)
		}
		mkfsArgs = append(mkfsArgs, dstPart)
	case "xfs":
		mkfsCmd = "mkfs.xfs"
		mkfsArgs = []string{"-f"}
		if srcPart.FSUUID != "" {
			mkfsArgs = append(mkfsArgs, "-m", "uuid="+srcPart.FSUUID)
		}
		if srcPart.FSLabel != "" {
			mkfsArgs = append(mkfsArgs, "-L", srcPart.FSLabel)
		}
		mkfsArgs = append(mkfsArgs, dstPart)
	case "btrfs":
		mkfsCmd = "mkfs.btrfs"
		mkfsArgs = []string{"-f"}
		if srcPart.FSUUID != "" {
			mkfsArgs = append(mkfsArgs, "-U", srcPart.FSUUID)
		}
		if srcPart.FSLabel != "" {
			mkfsArgs = append(mkfsArgs, "-L", srcPart.FSLabel)
		}
		mkfsArgs = append(mkfsArgs, dstPart)
	case "vfat":
		mkfsCmd = "mkfs.vfat"
		mkfsArgs = []string{"-F", "32"}
		if srcPart.FSLabel != "" {
			mkfsArgs = append(mkfsArgs, "-n", srcPart.FSLabel)
		}
		mkfsArgs = append(mkfsArgs, dstPart)
	default:
		return fmt.Errorf("unsupported filesystem %q for file-copy shrink", srcPart.FSType)
	}
	if out, err := runCloneCmd(ctx, 5*time.Minute, mkfsCmd, mkfsArgs...); err != nil {
		return fmt.Errorf("%s failed: %w (%s)", mkfsCmd, err, out)
	}

	srcMnt, err := os.MkdirTemp("", "bdr-src-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(srcMnt)
	dstMnt, err := os.MkdirTemp("", "bdr-dst-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dstMnt)

	if out, err := runCloneCmd(ctx, 20*time.Second, "mount", "-o", "ro", srcPart.Path, srcMnt); err != nil {
		return fmt.Errorf("mount source %s: %w (%s)", srcPart.Path, err, out)
	}
	defer exec.Command("umount", srcMnt).Run()

	if out, err := runCloneCmd(ctx, 20*time.Second, "mount", dstPart, dstMnt); err != nil {
		return fmt.Errorf("mount target %s: %w (%s)", dstPart, err, out)
	}
	defer func() {
		_ = exec.Command("sync").Run()
		_ = exec.Command("umount", dstMnt).Run()
	}()

	if _, err := exec.LookPath("rsync"); err == nil {
		if out, err := runCloneCmd(ctx, 2*time.Hour, "rsync", "-aHAX", "--numeric-ids", srcMnt+"/", dstMnt+"/"); err != nil {
			return fmt.Errorf("rsync failed: %w (%s)", err, out)
		}
		return nil
	}
	if out, err := runCloneCmd(ctx, 2*time.Hour, "cp", "-a", srcMnt+"/.", dstMnt+"/"); err != nil {
		return fmt.Errorf("cp -a failed: %w (%s)", err, out)
	}
	return nil
}

func postCloneBootFix(
	ctx context.Context,
	plan *ClonePlan,
	fix func(ctx context.Context, devPath string, disk pkgimg.Disk, warn func(string)),
	emit func(CloneProgress),
	warn func(string),
) {
	if !strings.EqualFold(plan.Source.Table, "gpt") {
		return
	}
	var esp *PlannedPartition
	for i := range plan.Partitions {
		if plan.Partitions[i].Source.Role == "esp" {
			esp = &plan.Partitions[i]
			break
		}
	}
	if esp == nil {
		return
	}
	emit(CloneProgress{Phase: "bootfix", PartNumber: esp.Source.Number, PartLabel: "ESP"})
	disk := pkgimg.Disk{
		Table:      "gpt",
		TotalBytes: plan.Target.SizeBytes,
		Partitions: []pkgimg.Partition{
			{
				Index:  esp.Source.Number,
				Offset: esp.TargetStart,
				Size:   esp.TargetSize,
				Role:   pkgimg.RoleESP,
			},
		},
	}
	fix(ctx, plan.Target.Path, disk, warn)
}

func runCloneCmd(parent context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}
