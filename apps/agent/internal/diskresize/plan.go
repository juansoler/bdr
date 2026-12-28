// Package diskresize implementa el planificador y ejecutor común de
// redimensionado de discos y particiones (clonado disco-a-disco y
// restauración con cambio de tamaño en Rescue ISO, Proxmox y VMware).
package diskresize

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// CloneMode define la estrategia de dimensionado de particiones al clonar o
// restaurar un disco origen en un disco destino.
type CloneMode string

const (
	CloneModeAuto         CloneMode = "auto"
	CloneModeKeep         CloneMode = "keep"
	CloneModeProportional CloneMode = "proportional"
	CloneModeExpandLast   CloneMode = "expand-last"
	CloneModeCustom       CloneMode = "custom"
)

// PartitionOp indica cómo se debe copiar/redimensionar cada partición.
type PartitionOp string

const (
	OpRawCopy        PartitionOp = "raw-copy"
	OpCopyAndGrow    PartitionOp = "copy-and-grow"
	OpShrinkFileCopy PartitionOp = "shrink-file-copy"
	OpShrinkNTFS     PartitionOp = "shrink-ntfs"
)

// TargetDisk describe el dispositivo o imagen destino para el planificador.
type TargetDisk struct {
	Path          string
	SizeBytes     int64
	ReadOnly      bool
	BlockedReason string
}

// Usable indica si el disco destino puede escribirse.
func (t TargetDisk) Usable() bool {
	return t.Path != "" && t.SizeBytes > 0 && !t.ReadOnly && t.BlockedReason == ""
}

// PartitionInfo describe una partición detectada en el disco origen.
type PartitionInfo struct {
	Number     int
	Name       string
	Path       string
	StartBytes int64
	SizeBytes  int64
	PartType   string
	PartUUID   string
	PartLabel  string
	Bootable   bool
	FSType     string
	FSLabel    string
	FSUUID     string
	Role       string // esp | msr | bios_boot | recovery | swap | data
	UsedBytes  int64
	MinBytes   int64
	Resizable  bool
	Shrinkable bool
}

// DiskLayout describe la tabla de particiones completa de un disco físico o virtual.
type DiskLayout struct {
	Path       string
	Name       string
	Model      string
	Table      string // gpt | dos | raw
	DiskID     string
	SectorSize int64
	SizeBytes  int64
	Partitions []PartitionInfo
}

// PlannedPartition vincula una partición origen con su ubicación, tamaño y
// operación planeada en el disco destino.
type PlannedPartition struct {
	Source      PartitionInfo
	TargetStart int64
	TargetSize  int64
	Op          PartitionOp
}

// ClonePlan resume un plan completo de clonado/redimensionado validado.
type ClonePlan struct {
	Source               DiskLayout
	Target               TargetDisk
	Mode                 CloneMode
	RawWholeDisk         bool
	Partitions           []PlannedPartition
	UsableStart          int64
	UsableEnd            int64
	UnallocatedBytes     int64
	Warnings             []string
	RequiresSourceShrink bool
}

const (
	CloneAlignBytes int64 = 1 << 20 // 1 MiB
	cloneAlignBytes int64 = CloneAlignBytes

	// GUIDs GPT conocidos.
	GUIDEFI      = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	GUIDMSR      = "e3c9e316-0b5c-4db8-817d-f92df00215ae"
	GUIDBIOSBoot = "21686148-6449-6e6f-744e-656564454649"
	GUIDRecovery = "de94bba4-06d1-4d40-a16a-bfd50179d6ac"
	GUIDSwap     = "0657fd6d-a4ab-43c4-84e5-0933c84b4f4f"

	cloneGUIDEFI      = GUIDEFI
	cloneGUIDMSR      = GUIDMSR
	cloneGUIDBIOSBoot = GUIDBIOSBoot
	cloneGUIDRecovery = GUIDRecovery
	cloneGUIDSwap     = GUIDSwap
)

// AlignDown redondea n hacia abajo al múltiplo de align más cercano.
func AlignDown(n, align int64) int64 { return alignDown(n, align) }

// MinSizeForPartition devuelve el tamaño mínimo seguro alineado a 1 MiB.
func MinSizeForPartition(p PartitionInfo) int64 { return minSizeForPartition(p) }

func alignDown(n, align int64) int64 {
	if align <= 0 || n <= 0 {
		return 0
	}
	return (n / align) * align
}

func alignUp(n, align int64) int64 {
	if align <= 0 || n <= 0 {
		return 0
	}
	rem := n % align
	if rem == 0 {
		return n
	}
	return n + (align - rem)
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func orStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// ClassifyPartition determina el rol y si una partición puede crecer o
// encogerse de forma segura.
func ClassifyPartition(p PartitionInfo) (role string, resizable bool, shrinkable bool) {
	pt := strings.ToLower(strings.TrimSpace(p.PartType))
	fs := strings.ToLower(strings.TrimSpace(p.FSType))

	switch pt {
	case cloneGUIDEFI, "0xef", "ef":
		return "esp", false, false
	case cloneGUIDMSR:
		return "msr", false, false
	case cloneGUIDBIOSBoot:
		return "bios_boot", false, false
	case cloneGUIDRecovery, "0x27", "27":
		return "recovery", false, false
	case cloneGUIDSwap, "0x82", "82":
		return "swap", false, false
	}

	if strings.HasPrefix(fs, "swap") {
		return "swap", false, false
	}

	switch fs {
	case "crypto_luks", "lvm2_member", "linux_raid_member", "zfs_member", "":
		return "data", false, false
	case "ext2", "ext3", "ext4", "xfs", "btrfs":
		return "data", true, true
	case "ntfs":
		return "data", true, p.MinBytes > 0
	default:
		return "data", false, false
	}
}

// PartitionDevicePath construye la ruta del nodo de partición para un disco.
// Los discos cuyo nombre acaba en dígito (nvme0n1, mmcblk0, loop0) usan 'p'.
func PartitionDevicePath(diskPath string, partNum int) string {
	if diskPath == "" {
		return fmt.Sprintf("%d", partNum)
	}
	last := diskPath[len(diskPath)-1]
	if last >= '0' && last <= '9' {
		return fmt.Sprintf("%sp%d", diskPath, partNum)
	}
	return fmt.Sprintf("%s%d", diskPath, partNum)
}

// ParseSizeInput interpreta una especificación de tamaño del operador:
// "orig"/"keep", "max"/"rest", porcentajes ("50%"), o unidades ("120G", "500M", "1.5T", "1024K").
func ParseSizeInput(raw string, origBytes, maxBytes int64) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty size input")
	}
	lower := strings.ToLower(s)
	switch lower {
	case "orig", "keep", "original":
		return alignUp(origBytes, cloneAlignBytes), nil
	case "max", "rest", "all":
		return alignDown(maxBytes, cloneAlignBytes), nil
	}

	if strings.HasSuffix(s, "%") {
		numStr := strings.TrimSpace(strings.TrimSuffix(s, "%"))
		pct, err := strconv.ParseFloat(numStr, 64)
		if err != nil || pct <= 0 || pct > 100 {
			return 0, fmt.Errorf("invalid percentage %q (must be between 0 and 100)", raw)
		}
		bytes := int64(math.Round(float64(maxBytes) * pct / 100.0))
		return alignDown(bytes, cloneAlignBytes), nil
	}

	split := len(s)
	for i, r := range s {
		if (r >= '0' && r <= '9') || r == '.' {
			continue
		}
		split = i
		break
	}
	numStr := strings.TrimSpace(s[:split])
	unit := strings.ToLower(strings.TrimSpace(s[split:]))
	if numStr == "" {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("invalid size value %q", raw)
	}

	var mult float64
	switch unit {
	case "", "b":
		mult = 1
	case "k", "kb":
		mult = 1000
	case "ki", "kib":
		mult = 1 << 10
	case "m", "mb":
		mult = 1000 * 1000
	case "mi", "mib":
		mult = 1 << 20
	case "g", "gb":
		mult = 1000 * 1000 * 1000
	case "gi", "gib":
		mult = 1 << 30
	case "t", "tb":
		mult = 1000 * 1000 * 1000 * 1000
	case "ti", "tib":
		mult = 1 << 40
	default:
		return 0, fmt.Errorf("unknown size unit %q in %q", unit, raw)
	}
	bytes := int64(math.Round(val * mult))
	if bytes < cloneAlignBytes {
		return cloneAlignBytes, nil
	}
	return alignDown(bytes, cloneAlignBytes), nil
}

func minSizeForPartition(p PartitionInfo) int64 {
	if !p.Resizable || !p.Shrinkable {
		return alignUp(p.SizeBytes, cloneAlignBytes)
	}
	floor := p.MinBytes
	if floor <= 0 {
		if p.UsedBytes > 0 {
			floor = p.UsedBytes + (64 << 20)
		} else {
			return alignUp(p.SizeBytes, cloneAlignBytes)
		}
	}
	floor = alignUp(floor, cloneAlignBytes)
	if floor > alignUp(p.SizeBytes, cloneAlignBytes) {
		floor = alignUp(p.SizeBytes, cloneAlignBytes)
	}
	if floor < cloneAlignBytes {
		floor = cloneAlignBytes
	}
	return floor
}

func opForPartition(p PartitionInfo, targetSize int64) (PartitionOp, bool) {
	if targetSize > p.SizeBytes && p.Resizable {
		return OpCopyAndGrow, false
	}
	if targetSize < p.SizeBytes {
		fs := strings.ToLower(strings.TrimSpace(p.FSType))
		if fs == "ntfs" {
			return OpShrinkNTFS, true
		}
		return OpShrinkFileCopy, false
	}
	return OpRawCopy, false
}

// BuildClonePlan calcula el plan completo de clonado/redimensionado según el
// modo elegido y los ajustes manuales opcionales.
func BuildClonePlan(src DiskLayout, target TargetDisk, mode CloneMode, customSizes map[int]int64) (*ClonePlan, error) {
	if src.Path == "" {
		return nil, fmt.Errorf("source disk path is empty")
	}
	if target.Path == "" {
		return nil, fmt.Errorf("target disk path is empty")
	}
	if src.Path == target.Path {
		return nil, fmt.Errorf("source and target disks cannot be the same device (%s)", src.Path)
	}
	if !target.Usable() {
		reason := target.BlockedReason
		if reason == "" {
			if target.ReadOnly {
				reason = "read-only"
			} else {
				reason = "invalid size"
			}
		}
		return nil, fmt.Errorf("target disk %s is not usable (%s)", target.Path, reason)
	}
	if mode == "" {
		mode = CloneModeKeep
	}

	table := strings.ToLower(strings.TrimSpace(src.Table))
	if table == "" {
		table = "raw"
	}

	// CloneModeAuto elige la estrategia natural según la relación de tamaños:
	// ampliar -> expand-last (si hay partición redimensionable);
	// reducir -> proportional;
	// igual o raw -> keep.
	if mode == CloneModeAuto {
		hasResizable := false
		for _, p := range src.Partitions {
			if p.Resizable {
				hasResizable = true
				break
			}
		}
		switch {
		case table == "raw" || len(src.Partitions) == 0:
			mode = CloneModeKeep
		case target.SizeBytes > src.SizeBytes && hasResizable:
			mode = CloneModeExpandLast
		case target.SizeBytes < src.SizeBytes:
			mode = CloneModeProportional
		default:
			mode = CloneModeKeep
		}
	}

	usableStart := cloneAlignBytes
	usableEnd := target.SizeBytes
	if table == "gpt" {
		usableEnd = target.SizeBytes - cloneAlignBytes
	}
	if usableEnd <= usableStart {
		return nil, fmt.Errorf("target disk %s (%s) is too small to hold a partition table",
			target.Path, humanBytes(target.SizeBytes))
	}
	usableSpan := usableEnd - usableStart

	parts := make([]PartitionInfo, len(src.Partitions))
	copy(parts, src.Partitions)
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].StartBytes != parts[j].StartBytes {
			return parts[i].StartBytes < parts[j].StartBytes
		}
		return parts[i].Number < parts[j].Number
	})

	plan := &ClonePlan{
		Source:      src,
		Target:      target,
		Mode:        mode,
		UsableStart: usableStart,
		UsableEnd:   usableEnd,
	}

	switch mode {
	case CloneModeKeep:
		if table == "raw" || len(parts) == 0 {
			if target.SizeBytes < src.SizeBytes {
				return nil, fmt.Errorf("target disk %s (%s) is smaller than raw source disk %s (%s)",
					target.Path, humanBytes(target.SizeBytes), src.Path, humanBytes(src.SizeBytes))
			}
			plan.RawWholeDisk = true
			plan.UnallocatedBytes = target.SizeBytes - src.SizeBytes
			return plan, nil
		}
		if target.SizeBytes >= src.SizeBytes {
			plan.RawWholeDisk = true
			plan.UnallocatedBytes = target.SizeBytes - src.SizeBytes
			if table == "gpt" && target.SizeBytes > src.SizeBytes {
				plan.Warnings = append(plan.Warnings,
					"GPT backup header will be relocated to the end of the larger target disk (sgdisk -e).")
			}
			for _, p := range parts {
				plan.Partitions = append(plan.Partitions, PlannedPartition{
					Source:      p,
					TargetStart: p.StartBytes,
					TargetSize:  p.SizeBytes,
					Op:          OpRawCopy,
				})
			}
			return plan, nil
		}
		var maxEnd int64
		for _, p := range parts {
			if end := p.StartBytes + p.SizeBytes; end > maxEnd {
				maxEnd = end
			}
		}
		if maxEnd > usableEnd {
			return nil, fmt.Errorf("partitions end at %s which exceeds target usable space %s; use proportional or custom mode",
				humanBytes(maxEnd), humanBytes(usableEnd))
		}
		plan.RawWholeDisk = false
		for _, p := range parts {
			plan.Partitions = append(plan.Partitions, PlannedPartition{
				Source:      p,
				TargetStart: p.StartBytes,
				TargetSize:  p.SizeBytes,
				Op:          OpRawCopy,
			})
		}
		plan.UnallocatedBytes = usableEnd - maxEnd
		return plan, nil

	case CloneModeExpandLast:
		if len(parts) == 0 {
			return nil, fmt.Errorf("source disk has no partitions to expand")
		}
		lastIdx := -1
		for i, p := range parts {
			if p.Resizable {
				lastIdx = i
			}
		}
		if lastIdx < 0 {
			return nil, fmt.Errorf("source disk has no resizable partition to expand")
		}
		var sumOrig int64
		for _, p := range parts {
			sumOrig += alignUp(p.SizeBytes, cloneAlignBytes)
		}
		if sumOrig > usableSpan {
			return nil, fmt.Errorf("original partitions (%s) do not fit on target disk (%s usable); use proportional or custom mode",
				humanBytes(sumOrig), humanBytes(usableSpan))
		}
		extra := alignDown(usableSpan-sumOrig, cloneAlignBytes)
		sizes := make([]int64, len(parts))
		for i, p := range parts {
			sizes[i] = alignUp(p.SizeBytes, cloneAlignBytes)
		}
		sizes[lastIdx] += extra
		return assemblePlan(plan, parts, sizes)

	case CloneModeProportional:
		if len(parts) == 0 {
			return nil, fmt.Errorf("source disk has no partitions to resize proportionally")
		}
		sizes, err := computeProportionalSizes(parts, usableSpan)
		if err != nil {
			return nil, err
		}
		return assemblePlan(plan, parts, sizes)

	case CloneModeCustom:
		if len(parts) == 0 {
			return nil, fmt.Errorf("source disk has no partitions to customize")
		}
		var base []int64
		if target.SizeBytes < src.SizeBytes {
			var err error
			base, err = computeProportionalSizes(parts, usableSpan)
			if err != nil {
				base = make([]int64, len(parts))
				for i, p := range parts {
					base[i] = alignUp(p.SizeBytes, cloneAlignBytes)
				}
			}
		} else {
			base = make([]int64, len(parts))
			for i, p := range parts {
				base[i] = alignUp(p.SizeBytes, cloneAlignBytes)
			}
		}
		for i, p := range parts {
			override, ok := customSizes[p.Number]
			if !ok {
				continue
			}
			override = alignDown(override, cloneAlignBytes)
			if override <= 0 {
				return nil, fmt.Errorf("partition #%d target size must be positive", p.Number)
			}
			minSz := minSizeForPartition(p)
			if !p.Resizable && override != alignUp(p.SizeBytes, cloneAlignBytes) {
				return nil, fmt.Errorf("partition #%d (%s/%s) is fixed and cannot be resized",
					p.Number, p.Role, p.FSType)
			}
			if override < minSz {
				return nil, fmt.Errorf("partition #%d target size %s is below minimum %s",
					p.Number, humanBytes(override), humanBytes(minSz))
			}
			base[i] = override
		}
		var total int64
		for _, sz := range base {
			total += sz
		}
		if total > usableSpan {
			return nil, fmt.Errorf("custom partition total (%s) exceeds target usable space (%s)",
				humanBytes(total), humanBytes(usableSpan))
		}
		return assemblePlan(plan, parts, base)

	default:
		return nil, fmt.Errorf("unknown clone mode: %q", mode)
	}
}

func computeProportionalSizes(parts []PartitionInfo, usableSpan int64) ([]int64, error) {
	sizes := make([]int64, len(parts))
	pinned := make([]bool, len(parts))
	floors := make([]int64, len(parts))

	var fixedTotal int64
	var floorTotal int64
	hasResizable := false
	for i, p := range parts {
		orig := alignUp(p.SizeBytes, cloneAlignBytes)
		if !p.Resizable {
			sizes[i] = orig
			pinned[i] = true
			fixedTotal += orig
			floors[i] = orig
		} else {
			hasResizable = true
			floors[i] = minSizeForPartition(p)
			floorTotal += floors[i]
		}
	}
	if !hasResizable {
		if fixedTotal > usableSpan {
			return nil, fmt.Errorf("no resizable partitions and fixed partitions (%s) exceed target usable space (%s)",
				humanBytes(fixedTotal), humanBytes(usableSpan))
		}
		return sizes, nil
	}

	avail := alignDown(usableSpan-fixedTotal, cloneAlignBytes)
	if floorTotal > avail {
		return nil, fmt.Errorf("minimum required space (%s) exceeds target usable space (%s)",
			humanBytes(fixedTotal+floorTotal), humanBytes(usableSpan))
	}

	for {
		var unlockedWeight int64
		var lockedSum int64
		for i, p := range parts {
			if pinned[i] {
				if p.Resizable {
					lockedSum += sizes[i]
				}
				continue
			}
			unlockedWeight += p.SizeBytes
		}
		if unlockedWeight == 0 {
			break
		}
		remAvail := avail - lockedSum
		clamped := false
		for i, p := range parts {
			if pinned[i] {
				continue
			}
			share := int64(math.Floor(float64(remAvail) * (float64(p.SizeBytes) / float64(unlockedWeight))))
			share = alignDown(share, cloneAlignBytes)
			if share < floors[i] {
				sizes[i] = floors[i]
				pinned[i] = true
				clamped = true
			} else {
				sizes[i] = share
			}
		}
		if !clamped {
			break
		}
	}

	var totalAssigned int64
	largestIdx := -1
	for i, p := range parts {
		totalAssigned += sizes[i]
		if p.Resizable && (largestIdx < 0 || sizes[i] > sizes[largestIdx]) {
			largestIdx = i
		}
	}
	remainder := alignDown(usableSpan-totalAssigned, cloneAlignBytes)
	if remainder > 0 && largestIdx >= 0 {
		sizes[largestIdx] += remainder
	}
	return sizes, nil
}

func assemblePlan(plan *ClonePlan, parts []PartitionInfo, sizes []int64) (*ClonePlan, error) {
	cursor := plan.UsableStart
	var total int64
	for i, p := range parts {
		sz := sizes[i]
		if cursor+sz > plan.UsableEnd {
			return nil, fmt.Errorf("partition #%d exceeds target disk boundary (%s > %s)",
				p.Number, humanBytes(cursor+sz), humanBytes(plan.UsableEnd))
		}
		op, reqSrcShrink := opForPartition(p, sz)
		if reqSrcShrink {
			plan.RequiresSourceShrink = true
		}
		plan.Partitions = append(plan.Partitions, PlannedPartition{
			Source:      p,
			TargetStart: cursor,
			TargetSize:  sz,
			Op:          op,
		})
		cursor += sz
		total += sz
	}
	plan.UnallocatedBytes = plan.UsableEnd - (plan.UsableStart + total)
	if plan.UnallocatedBytes < 0 {
		plan.UnallocatedBytes = 0
	}
	if plan.RequiresSourceShrink {
		plan.Warnings = append(plan.Warnings,
			"Shrinking an NTFS partition requires resizing it on the source disk (Disk A) before copying.")
	}
	return plan, nil
}
