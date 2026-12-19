package proxmox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type pvesmStatusRow struct {
	Name       string
	Type       string
	Status     string
	TotalBytes uint64
	UsedBytes  uint64
	AvailBytes uint64
}

// Scan discovers storages, ZFS datasets, LVM volumes, QEMU/LXC guests, and orphan volumes.
func Scan(ctx context.Context, env Env) (*NodeInventory, error) {
	env = env.withDefaults()

	hostname := "pve"
	if env.Hostname != nil {
		if h, err := env.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			hostname = strings.Split(strings.TrimSpace(h), ".")[0]
		}
	}

	inv := &NodeInventory{
		Hostname:  hostname,
		ScannedAt: env.Now(),
	}

	if out, err := runCmdString(ctx, env.Runner, "pveversion"); err == nil {
		inv.PVEVersion = parsePVEVersion(out)
	}

	// 1. Parse /etc/pve/storage.cfg and merge pvesm status.
	storageCfgPath := filepath.Join(env.PVEDir, "storage.cfg")
	if rawCfg, err := os.ReadFile(storageCfgPath); err == nil {
		inv.Storages = ParseStorageCfg(string(rawCfg))
	} else {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("read %s: %v", storageCfgPath, err))
	}

	statusMap := map[string]pvesmStatusRow{}
	if out, err := runCmdString(ctx, env.Runner, "pvesm", "status"); err == nil {
		statusMap = ParsePVESMStatus(out)
	} else {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("pvesm status: %v", err))
	}
	inv.Storages = mergeStorages(inv.Storages, statusMap)

	// 2. Scan ZFS datasets and snapshots.
	if out, err := runCmdString(ctx, env.Runner, "zfs", "list", "-H", "-p", "-o", "name,type,used,avail,refer,mountpoint"); err == nil {
		inv.ZFSDatasets = ParseZFSList(out)
		if snapOut, serr := runCmdString(ctx, env.Runner, "zfs", "list", "-H", "-t", "snapshot", "-o", "name"); serr == nil {
			attachZFSSnapshots(inv.ZFSDatasets, snapOut)
		}
	} else {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("zfs list skipped: %v", err))
	}

	// 3. Scan LVM volumes.
	if out, err := runCmdString(ctx, env.Runner, "lvs", "--noheadings", "--units", "b", "--nosuffix", "--separator", "|", "-o", "lv_name,vg_name,lv_size,pool_lv,data_percent"); err == nil {
		inv.LVMVolumes = ParseLVS(out)
	} else {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("lvs skipped: %v", err))
	}

	// 4. Scan QEMU and LXC guest configs.
	guests, guestWarnings := scanGuests(env.PVEDir, hostname)
	inv.Guests = guests
	inv.Warnings = append(inv.Warnings, guestWarnings...)

	// 5. Cross-check pvesm list on active storages to detect orphan volumes.
	referenced := make(map[string]bool)
	for _, g := range inv.Guests {
		for _, v := range g.Volumes {
			referenced[v.VolID] = true
		}
	}
	for _, st := range inv.Storages {
		if st.Status != "active" || st.Disabled {
			continue
		}
		out, err := runCmdString(ctx, env.Runner, "pvesm", "list", st.Name)
		if err != nil {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("pvesm list %s: %v", st.Name, err))
			continue
		}
		for _, vol := range ParsePVESMList(out) {
			if vol.Content != "" && vol.Content != "images" && vol.Content != "rootdir" {
				continue
			}
			if !referenced[vol.VolID] {
				inv.Orphans = append(inv.Orphans, vol)
			}
		}
	}
	sort.Slice(inv.Orphans, func(i, j int) bool {
		return inv.Orphans[i].VolID < inv.Orphans[j].VolID
	})

	return inv, nil
}

func parsePVEVersion(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "pve-manager/") {
			parts := strings.Split(line, "/")
			if len(parts) >= 2 {
				return strings.TrimSpace(parts[1])
			}
		}
	}
	return strings.TrimSpace(raw)
}

// ParseStorageCfg parses /etc/pve/storage.cfg into StorageInfo entries.
func ParseStorageCfg(raw string) []StorageInfo {
	var storages []StorageInfo
	var cur *StorageInfo

	flush := func() {
		if cur != nil {
			if cur.Disabled {
				cur.Status = "inactive"
			} else {
				cur.Status = "active"
			}
			storages = append(storages, *cur)
			cur = nil
		}
	}

	for _, rawLine := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		isIndented := strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t")
		if !isIndented && strings.Contains(trimmed, ":") {
			flush()
			parts := strings.SplitN(trimmed, ":", 2)
			stType := strings.TrimSpace(parts[0])
			stName := strings.TrimSpace(parts[1])
			if stType != "" && stName != "" {
				cur = &StorageInfo{
					Name:   stName,
					Type:   stType,
					Status: "active",
				}
			}
			continue
		}
		if cur == nil {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		key := fields[0]
		val := strings.TrimSpace(strings.TrimPrefix(trimmed, key))
		switch key {
		case "path":
			cur.Path = val
		case "pool":
			cur.Pool = val
		case "vgname":
			cur.VGName = val
		case "thinpool":
			cur.ThinPool = val
		case "content":
			for _, c := range strings.Split(val, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					cur.Content = append(cur.Content, c)
				}
			}
		case "disable":
			cur.Disabled = val == "1" || strings.EqualFold(val, "true")
		case "shared":
			cur.Shared = val == "1" || strings.EqualFold(val, "true")
		}
	}
	flush()
	return storages
}

// ParsePVESMStatus parses `pvesm status` output (sizes in KiB converted to bytes).
func ParsePVESMStatus(raw string) map[string]pvesmStatusRow {
	rows := make(map[string]pvesmStatusRow)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Name ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		row := pvesmStatusRow{
			Name:   fields[0],
			Type:   fields[1],
			Status: strings.ToLower(fields[2]),
		}
		if len(fields) >= 6 {
			row.TotalBytes = parseKiBToBytes(fields[3])
			row.UsedBytes = parseKiBToBytes(fields[4])
			row.AvailBytes = parseKiBToBytes(fields[5])
		}
		rows[row.Name] = row
	}
	return rows
}

func parseKiBToBytes(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return 0
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return v * 1024
}

func mergeStorages(cfgStorages []StorageInfo, statusMap map[string]pvesmStatusRow) []StorageInfo {
	seen := make(map[string]bool, len(cfgStorages))
	out := make([]StorageInfo, 0, len(cfgStorages)+len(statusMap))
	for _, st := range cfgStorages {
		seen[st.Name] = true
		if row, ok := statusMap[st.Name]; ok {
			st.Status = row.Status
			st.TotalBytes = row.TotalBytes
			st.UsedBytes = row.UsedBytes
			st.AvailBytes = row.AvailBytes
		}
		if st.Disabled {
			st.Status = "inactive"
		}
		out = append(out, st)
	}
	// Include storages reported by pvesm status that were absent from storage.cfg.
	var extraNames []string
	for name := range statusMap {
		if !seen[name] {
			extraNames = append(extraNames, name)
		}
	}
	sort.Strings(extraNames)
	for _, name := range extraNames {
		row := statusMap[name]
		out = append(out, StorageInfo{
			Name:       row.Name,
			Type:       row.Type,
			Status:     row.Status,
			TotalBytes: row.TotalBytes,
			UsedBytes:  row.UsedBytes,
			AvailBytes: row.AvailBytes,
		})
	}
	return out
}

// ParseZFSList parses `zfs list -H -p -o name,type,used,avail,refer,mountpoint`.
func ParseZFSList(raw string) []ZFSDatasetInfo {
	var out []ZFSDatasetInfo
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 6 {
			cols = strings.Fields(line)
			if len(cols) < 6 {
				continue
			}
		}
		name := strings.TrimSpace(cols[0])
		dsType := strings.TrimSpace(cols[1])
		used, _ := strconv.ParseUint(strings.TrimSpace(cols[2]), 10, 64)
		avail, _ := strconv.ParseUint(strings.TrimSpace(cols[3]), 10, 64)
		refer, _ := strconv.ParseUint(strings.TrimSpace(cols[4]), 10, 64)
		mp := strings.TrimSpace(cols[5])
		if mp == "-" || mp == "none" {
			mp = ""
		}
		out = append(out, ZFSDatasetInfo{
			Name:       name,
			Type:       dsType,
			Role:       classifyZFSRole(name),
			UsedBytes:  used,
			AvailBytes: avail,
			ReferBytes: refer,
			Mountpoint: mp,
		})
	}
	return out
}

func classifyZFSRole(name string) string {
	idx := strings.LastIndex(name, "/")
	if idx < 0 {
		return "pool_root"
	}
	leaf := name[idx+1:]
	if strings.HasPrefix(leaf, "subvol-") || strings.HasPrefix(leaf, "vm-") || strings.HasPrefix(leaf, "base-") {
		return "pve_volume"
	}
	return "dataset"
}

func attachZFSSnapshots(datasets []ZFSDatasetInfo, snapOut string) {
	byName := make(map[string]*ZFSDatasetInfo, len(datasets))
	for i := range datasets {
		byName[datasets[i].Name] = &datasets[i]
	}
	for _, line := range strings.Split(snapOut, "\n") {
		snap := strings.TrimSpace(line)
		if snap == "" {
			continue
		}
		dsName, snapPart, ok := strings.Cut(snap, "@")
		if !ok {
			continue
		}
		if ds, exists := byName[dsName]; exists {
			ds.Snapshots = append(ds.Snapshots, snapPart)
		}
	}
}

// ParseLVS parses `lvs --noheadings --units b --nosuffix --separator '|' -o lv_name,vg_name,lv_size,pool_lv,data_percent`.
func ParseLVS(raw string) []LVMVolumeInfo {
	var out []LVMVolumeInfo
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 3 {
			continue
		}
		sz, _ := strconv.ParseUint(strings.TrimSpace(cols[2]), 10, 64)
		var pool string
		if len(cols) >= 4 {
			pool = strings.TrimSpace(cols[3])
		}
		var pct float64
		if len(cols) >= 5 {
			pct, _ = strconv.ParseFloat(strings.TrimSpace(cols[4]), 64)
		}
		out = append(out, LVMVolumeInfo{
			LVName:      strings.TrimSpace(cols[0]),
			VGName:      strings.TrimSpace(cols[1]),
			SizeBytes:   sz,
			PoolLV:      pool,
			DataPercent: pct,
		})
	}
	return out
}

func scanGuests(pveDir, hostname string) ([]GuestInfo, []string) {
	var guests []GuestInfo
	var warnings []string

	type dirSpec struct {
		guestType string
		dirs      []string
	}
	specs := []dirSpec{
		{
			guestType: "qemu",
			dirs: []string{
				filepath.Join(pveDir, "qemu-server"),
				filepath.Join(pveDir, "nodes", hostname, "qemu-server"),
			},
		},
		{
			guestType: "lxc",
			dirs: []string{
				filepath.Join(pveDir, "lxc"),
				filepath.Join(pveDir, "nodes", hostname, "lxc"),
			},
		},
	}

	seen := map[string]bool{}
	for _, spec := range specs {
		for _, dir := range spec.dirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
					continue
				}
				base := strings.TrimSuffix(e.Name(), ".conf")
				vmid, err := strconv.Atoi(base)
				if err != nil || vmid <= 0 {
					continue
				}
				uniqKey := fmt.Sprintf("%s:%d", spec.guestType, vmid)
				if seen[uniqKey] {
					continue
				}
				seen[uniqKey] = true
				confPath := filepath.Join(dir, e.Name())
				raw, rerr := os.ReadFile(confPath)
				if rerr != nil {
					warnings = append(warnings, fmt.Sprintf("read %s: %v", confPath, rerr))
					continue
				}
				guests = append(guests, ParseGuestConfig(vmid, spec.guestType, confPath, string(raw)))
			}
		}
	}

	sort.Slice(guests, func(i, j int) bool {
		return guests[i].VMID < guests[j].VMID
	})
	return guests, warnings
}

// ParseGuestConfig parses a QEMU or LXC .conf file, stopping before [snapshot] sections.
func ParseGuestConfig(vmid int, guestType, configPath, raw string) GuestInfo {
	g := GuestInfo{
		VMID:       vmid,
		Type:       guestType,
		ConfigPath: configPath,
		Status:     "unknown",
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Snapshot sections ([pre-upgrade], etc.) appear at the bottom of PVE .conf files.
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)

		if (guestType == "qemu" && k == "name") || (guestType == "lxc" && k == "hostname") {
			g.Name = v
			continue
		}
		if !isGuestVolumeKey(k) {
			continue
		}
		if v == "" || strings.EqualFold(v, "none") || strings.Contains(v, "media=cdrom") {
			continue
		}
		fields := strings.Split(v, ",")
		target := strings.TrimSpace(fields[0])
		if target == "" || strings.EqualFold(target, "none") {
			continue
		}

		if strings.HasPrefix(target, "/") {
			bm := BindMountRef{Key: k, HostPath: target}
			for _, f := range fields[1:] {
				if gp, ok := strings.CutPrefix(strings.TrimSpace(f), "mp="); ok {
					bm.GuestPath = gp
				}
			}
			g.BindMounts = append(g.BindMounts, bm)
			continue
		}

		storageName, _, hasColon := strings.Cut(target, ":")
		if !hasColon {
			continue
		}
		vol := VolumeRef{
			Storage:   storageName,
			VolID:     target,
			Key:       k,
			OwnerVMID: vmid,
			OwnerType: guestType,
		}
		for _, f := range fields[1:] {
			if szStr, ok := strings.CutPrefix(strings.TrimSpace(f), "size="); ok {
				vol.SizeBytes = parsePVESizeBytes(szStr)
			}
		}
		g.Volumes = append(g.Volumes, vol)
	}
	return g
}

func isGuestVolumeKey(k string) bool {
	if k == "rootfs" || k == "efidisk0" || k == "tpmstate0" {
		return true
	}
	for _, prefix := range []string{"mp", "scsi", "sata", "ide", "virtio", "unused"} {
		if strings.HasPrefix(k, prefix) && len(k) > len(prefix) {
			if _, err := strconv.Atoi(k[len(prefix):]); err == nil {
				return true
			}
		}
	}
	return false
}

func parsePVESizeBytes(s string) uint64 {
	s = strings.TrimSpace(strings.TrimSuffix(s, "B"))
	if s == "" {
		return 0
	}
	last := s[len(s)-1]
	mult := uint64(1)
	numPart := s
	switch last {
	case 'T', 't':
		mult = 1024 * 1024 * 1024 * 1024
		numPart = s[:len(s)-1]
	case 'G', 'g':
		mult = 1024 * 1024 * 1024
		numPart = s[:len(s)-1]
	case 'M', 'm':
		mult = 1024 * 1024
		numPart = s[:len(s)-1]
	case 'K', 'k':
		mult = 1024
		numPart = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(numPart, 64)
	if err != nil || val < 0 {
		return 0
	}
	return uint64(val * float64(mult))
}

// ParsePVESMList parses `pvesm list <storage>` output.
func ParsePVESMList(raw string) []VolumeRef {
	var out []VolumeRef
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Volid ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		volid := fields[0]
		storageName, _, _ := strings.Cut(volid, ":")
		sz, _ := strconv.ParseUint(fields[3], 10, 64)
		var vmid int
		if len(fields) >= 5 {
			vmid, _ = strconv.Atoi(fields[4])
		}
		out = append(out, VolumeRef{
			Storage:   storageName,
			VolID:     volid,
			Format:    fields[1],
			Content:   fields[2],
			SizeBytes: sz,
			OwnerVMID: vmid,
		})
	}
	return out
}
