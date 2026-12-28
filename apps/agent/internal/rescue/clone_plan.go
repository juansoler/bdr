package rescue

import "github.com/juansoler/bdr/apps/agent/internal/diskresize"

// Re-exportaciones desde internal/diskresize para mantener compatibilidad
// total con el asistente de clonado y sus tests existentes.
type (
	CloneMode        = diskresize.CloneMode
	PartitionOp      = diskresize.PartitionOp
	PartitionInfo    = diskresize.PartitionInfo
	DiskLayout       = diskresize.DiskLayout
	TargetDisk       = diskresize.TargetDisk
	PlannedPartition = diskresize.PlannedPartition
	ClonePlan        = diskresize.ClonePlan
)

const (
	CloneModeAuto         = diskresize.CloneModeAuto
	CloneModeKeep         = diskresize.CloneModeKeep
	CloneModeProportional = diskresize.CloneModeProportional
	CloneModeExpandLast   = diskresize.CloneModeExpandLast
	CloneModeCustom       = diskresize.CloneModeCustom

	OpRawCopy        = diskresize.OpRawCopy
	OpCopyAndGrow    = diskresize.OpCopyAndGrow
	OpShrinkFileCopy = diskresize.OpShrinkFileCopy
	OpShrinkNTFS     = diskresize.OpShrinkNTFS

	cloneAlignBytes   = diskresize.CloneAlignBytes
	cloneGUIDEFI      = diskresize.GUIDEFI
	cloneGUIDMSR      = diskresize.GUIDMSR
	cloneGUIDBIOSBoot = diskresize.GUIDBIOSBoot
	cloneGUIDRecovery = diskresize.GUIDRecovery
	cloneGUIDSwap     = diskresize.GUIDSwap
)

func alignDown(n, align int64) int64           { return diskresize.AlignDown(n, align) }
func minSizeForPartition(p PartitionInfo) int64 { return diskresize.MinSizeForPartition(p) }

func ClassifyPartition(p PartitionInfo) (string, bool, bool) {
	return diskresize.ClassifyPartition(p)
}

func partitionDevicePath(diskPath string, partNum int) string {
	return diskresize.PartitionDevicePath(diskPath, partNum)
}

func ParseSizeInput(raw string, origBytes, maxBytes int64) (int64, error) {
	return diskresize.ParseSizeInput(raw, origBytes, maxBytes)
}

// BuildClonePlan calcula el plan completo de clonado disco-a-disco delegando
// en el planificador común diskresize.BuildClonePlan.
func BuildClonePlan(src DiskLayout, target CandidateDisk, mode CloneMode, customSizes map[int]int64) (*ClonePlan, error) {
	return diskresize.BuildClonePlan(src, diskresize.TargetDisk{
		Path:          target.Path,
		SizeBytes:     target.SizeBytes,
		ReadOnly:      target.ReadOnly,
		BlockedReason: target.BlockedReason,
	}, mode, customSizes)
}
