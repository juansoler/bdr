// Detección del cargador EFI real dentro de la ESP restaurada y registro de la
// entrada NVRAM correspondiente. Ni todos los Linux instalan el cargador
// removible \EFI\BOOT\BOOTX64.EFI (Fedora, RHEL, Arch no lo hacen), ni todos
// usan el mismo nombre de vendor: registrar una ruta fija deja equipos que no
// arrancan. Aquí se monta la ESP (losetup + mount), se busca el cargador que
// realmente existe y se crea la entrada con esa ruta.
//
// Todo es best-effort: los fallos se reportan como aviso y nunca interrumpen
// una restauración que ya terminó correctamente.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// execCmd ejecuta un comando corto y devuelve su salida combinada. Es una
// variable para poder sustituirla en las pruebas unitarias.
var execCmd = runShortCmd

// efiFirmwarePath es el punto de montaje de efivarfs; variable para pruebas.
var efiFirmwarePath = "/sys/firmware/efi"

// mountESPFunc monta la partición ESP de un dispositivo; variable para pruebas.
var mountESPFunc = mountESPLoop

// espLoader describe un cargador EFI encontrado dentro de la ESP.
type espLoader struct {
	Path   string // ruta EFI con barras invertidas: \EFI\ubuntu\shimx64.efi
	Vendor string // primer nivel bajo EFI (ubuntu, Microsoft, Boot…)
	Label  string // etiqueta legible para la entrada NVRAM
	Kind   string // windows | shim | grub | systemd | vendor | fallback
	Score  int    // prioridad de elección (mayor = preferido)
}

// etiquetas conocidas de distribuidores; el resto se muestra como «BDR <vendor>».
var espVendorLabels = map[string]string{
	"ubuntu":              "Ubuntu",
	"fedora":              "Fedora",
	"debian":              "Debian",
	"centos":              "CentOS",
	"redhat":              "Red Hat Enterprise Linux",
	"rhel":                "Red Hat Enterprise Linux",
	"rocky":               "Rocky Linux",
	"almalinux":           "AlmaLinux",
	"opensuse":            "openSUSE",
	"opensuse-secureboot": "openSUSE",
	"sles":                "SUSE Linux Enterprise",
	"suse":                "SUSE",
	"arch":                "Arch Linux",
	"manjaro":             "Manjaro",
	"pop":                 "Pop!_OS",
	"pop-os":              "Pop!_OS",
	"linuxmint":           "Linux Mint",
	"mint":                "Linux Mint",
	"kali":                "Kali Linux",
	"gentoo":              "Gentoo",
	"nixos":               "NixOS",
	"void":                "Void Linux",
	"elementary":          "elementary OS",
	"zorin":               "Zorin OS",
	"neon":                "KDE neon",
	"systemd":             "systemd-boot",
	"microsoft":           "Windows Boot Manager",
}

// detectESPLoader recorre una ESP ya montada y devuelve el cargador que debe
// registrarse. La prioridad es deliberada: shim antes que grub para no romper
// Secure Boot, y el cargador removible como último recurso. `hint` (versión del
// sistema origen) solo desempata entre cargadores distintos.
func detectESPLoader(root, hint string) (espLoader, bool) {
	efiDir, ok := resolveCasePath(root, []string{"EFI"})
	if !ok {
		return espLoader{}, false
	}
	hint = strings.ToLower(hint)
	var cands []espLoader

	if p, ok := resolveCasePath(root, []string{"EFI", "Microsoft", "Boot", "bootmgfw.efi"}); ok {
		cands = append(cands, espLoader{
			Path: efiPathOf(root, p), Vendor: "Microsoft",
			Label: "Windows Boot Manager", Kind: "windows", Score: 100,
		})
	}

	if dirs, err := os.ReadDir(efiDir); err == nil {
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			vendor := d.Name()
			if strings.EqualFold(vendor, "Boot") {
				if p, ok := resolveCasePath(root, []string{"EFI", vendor, "bootx64.efi"}); ok {
					cands = append(cands, espLoader{
						Path: efiPathOf(root, p), Vendor: vendor,
						Label: "BDR Restored OS", Kind: "fallback", Score: 10,
					})
				}
				continue
			}
			add := func(name string, score int, kind string) {
				p, ok := resolveCasePath(root, []string{"EFI", vendor, name})
				if !ok {
					return
				}
				cands = append(cands, espLoader{
					Path: efiPathOf(root, p), Vendor: vendor,
					Label: espVendorLabel(vendor), Kind: kind, Score: score,
				})
			}
			add("shimx64.efi", 90, "shim")
			add("grubx64.efi", 80, "grub")
			add("systemd-bootx64.efi", 70, "systemd")
			add("bootx64.efi", 60, "vendor")
		}
	}
	if len(cands) == 0 {
		return espLoader{}, false
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		mi, mj := espLoaderMatchesHint(cands[i], hint), espLoaderMatchesHint(cands[j], hint)
		if mi != mj {
			return mi
		}
		return strings.ToLower(cands[i].Vendor) < strings.ToLower(cands[j].Vendor)
	})
	return cands[0], true
}

func espLoaderMatchesHint(l espLoader, hint string) bool {
	if hint == "" {
		return false
	}
	v := strings.ToLower(l.Vendor)
	return strings.Contains(hint, v) || strings.Contains(strings.ToLower(l.Label), hint)
}

func espVendorLabel(vendor string) string {
	if label, ok := espVendorLabels[strings.ToLower(vendor)]; ok {
		return label
	}
	return "BDR " + vendor
}

// efiPathOf convierte una ruta del sistema de ficheros montado en la ruta EFI
// que espera el firmware: \EFI\ubuntu\shimx64.efi.
func efiPathOf(root, full string) string {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	clean := parts[:0]
	for _, p := range parts {
		if p != "" && p != "." {
			clean = append(clean, p)
		}
	}
	return "\\" + strings.Join(clean, "\\")
}

// espPartition devuelve el número de partición (1-based, tal y como lo espera
// efibootmgr --part) y su descriptor para la ESP del disco.
func espPartition(disk pkgimg.Disk) (int, pkgimg.Partition, bool) {
	for i, p := range disk.Partitions {
		if p.Role != pkgimg.RoleESP || p.Size <= 0 {
			continue
		}
		n := p.Index
		if n <= 0 {
			n = i + 1
		}
		return n, p, true
	}
	return 0, pkgimg.Partition{}, false
}

// mountESPLoop expone la partición ESP como un montaje temporal usando un
// dispositivo loop con offset (no depende de que el kernel haya creado los
// nodos de partición tras la restauración). Se admiten tanto util-linux como
// el losetup de busybox que lleva la ISO (sin --sizelimit ni --show).
func mountESPLoop(ctx context.Context, dev string, part pkgimg.Partition, writable bool) (string, func(), error) {
	noop := func() {}
	if part.Offset <= 0 || part.Size <= 0 {
		return "", noop, fmt.Errorf("the manifest ESP partition has no offset/size")
	}
	loop, detach, err := attachLoop(ctx, dev, part)
	if err != nil {
		return "", noop, err
	}
	mnt, err := os.MkdirTemp("", "bdr-esp-*")
	if err != nil {
		detach()
		return "", noop, err
	}
	mode := "ro"
	if writable {
		mode = "rw"
	}
	if out, merr := execCmd(ctx, 20*time.Second, "mount", "-t", "vfat", "-o", mode, loop, mnt); merr != nil {
		// Segundo intento dejando que mount autodetecte el sistema de ficheros.
		out2, merr2 := execCmd(ctx, 20*time.Second, "mount", "-o", mode, loop, mnt)
		if merr2 != nil {
			detach()
			_ = os.RemoveAll(mnt)
			return "", noop, fmt.Errorf("montar ESP %s: %v (%s / %s)",
				loop, merr, strings.TrimSpace(out), strings.TrimSpace(out2))
		}
	}
	cleanup := func() {
		_, _ = execCmd(context.Background(), 20*time.Second, "umount", mnt)
		detach()
		_ = os.RemoveAll(mnt)
	}
	return mnt, cleanup, nil
}

// attachLoop asocia la partición a un dispositivo loop y devuelve su ruta.
func attachLoop(ctx context.Context, dev string, part pkgimg.Partition) (string, func(), error) {
	noop := func() {}
	off := strconv.FormatInt(part.Offset, 10)
	size := strconv.FormatInt(part.Size, 10)
	detach := func(loop string) func() {
		return func() {
			_, _ = execCmd(context.Background(), 15*time.Second, "losetup", "-d", loop)
		}
	}

	// util-linux: offset + tamaño + dispositivo libre, todo en un paso.
	for _, args := range [][]string{
		{"--offset", off, "--sizelimit", size, "--find", "--show", dev},
		{"--offset", off, "--find", "--show", dev},
	} {
		if out, err := execCmd(ctx, 20*time.Second, "losetup", args...); err == nil {
			if loop := firstLoopDevice(out); loop != "" {
				return loop, detach(loop), nil
			}
		}
	}

	// busybox: no admite --sizelimit ni --show. Se pide el primer loop libre y
	// se asocia con -o; el tamaño no hace falta, el driver vfat lee la
	// geometría del superbloque.
	out, err := execCmd(ctx, 10*time.Second, "losetup", "-f")
	if err != nil {
		return "", noop, fmt.Errorf("losetup -f: %w", err)
	}
	loop := firstLoopDevice(out)
	if loop == "" {
		return "", noop, fmt.Errorf("losetup -f returned no device (%q)", strings.TrimSpace(out))
	}
	if out, err := execCmd(ctx, 20*time.Second, "losetup", "-o", off, loop, dev); err != nil {
		return "", noop, fmt.Errorf("losetup -o %s %s %s: %w (%s)", off, loop, dev, err, strings.TrimSpace(out))
	}
	return loop, detach(loop), nil
}

func firstLoopDevice(out string) string {
	for _, f := range strings.Fields(out) {
		if strings.HasPrefix(f, "/dev/loop") {
			return strings.TrimSpace(f)
		}
	}
	return ""
}

// efiEntry es una entrada Boot#### de la NVRAM tal y como la lista efibootmgr -v.
type efiEntry struct {
	Num    string
	Label  string
	Loader string // \EFI\...\cargador.efi (vacío si no es una ruta de fichero)
}

// parseEfibootmgrVerbose interpreta la salida de `efibootmgr` / `efibootmgr -v`.
func parseEfibootmgrVerbose(out string) (bootOrder []string, entries []efiEntry) {
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(strings.TrimRight(line, "\r"))
		switch {
		case strings.HasPrefix(t, "BootOrder:"):
			if f := strings.Fields(strings.TrimPrefix(t, "BootOrder:")); len(f) > 0 {
				bootOrder = strings.Split(f[0], ",")
			}
		case isBootEntryLine(t):
			e := efiEntry{Num: t[4:8]}
			rest := t[8:]
			if strings.HasPrefix(rest, "*") {
				rest = rest[1:]
			}
			if i := strings.IndexByte(rest, '\t'); i >= 0 {
				e.Label = strings.TrimSpace(rest[:i])
			} else {
				e.Label = strings.TrimSpace(rest)
			}
			if i := strings.Index(rest, "File("); i >= 0 {
				if j := strings.IndexByte(rest[i+5:], ')'); j >= 0 {
					e.Loader = rest[i+5 : i+5+j]
				}
			}
			entries = append(entries, e)
		}
	}
	return bootOrder, entries
}

// isBootEntryLine distingue «Boot0000* etiqueta…» de «BootOrder:»/«BootCurrent:».
func isBootEntryLine(s string) bool {
	if len(s) < 9 || !strings.HasPrefix(s, "Boot") {
		return false
	}
	for _, c := range s[4:8] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func normalizeESPPath(p string) string {
	return strings.TrimSuffix(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")), "/")
}

func splitESPPath(p string) []string {
	var parts []string
	for _, s := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return parts
}

// espLoaderPresent indica si la ruta EFI existe realmente dentro de la ESP
// montada (se usa para saber si ya había una entrada de este mismo disco).
func espLoaderPresent(mnt, loaderPath string) bool {
	parts := splitESPPath(loaderPath)
	if len(parts) == 0 {
		return false
	}
	_, ok := resolveCasePath(mnt, parts)
	return ok
}

func firstBootNumber(out string) string {
	_, entries := parseEfibootmgrVerbose(out)
	if len(entries) > 0 {
		return entries[len(entries)-1].Num
	}
	return ""
}

// createUEFIEntry registra una entrada NVRAM y devuelve su número Boot####.
func createUEFIEntry(ctx context.Context, dev string, partNum int, loader, label string) (string, error) {
	out, err := execCmd(ctx, 20*time.Second, "efibootmgr", "--create",
		"--disk", dev, "--part", strconv.Itoa(partNum),
		"--label", label, "--loader", loader)
	if err != nil {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(out))
	}
	return firstBootNumber(out), nil
}

// prependBootOrder coloca la entrada recién creada la primera de BootOrder.
func prependBootOrder(ctx context.Context, num string) error {
	out, err := execCmd(ctx, 10*time.Second, "efibootmgr")
	if err != nil {
		return err
	}
	order, _ := parseEfibootmgrVerbose(out)
	next := []string{num}
	for _, n := range order {
		n = strings.TrimSpace(n)
		if n != "" && n != num {
			next = append(next, n)
		}
	}
	_, err = execCmd(ctx, 10*time.Second, "efibootmgr", "--bootorder", strings.Join(next, ","))
	return err
}

func manifestBootMode(manifest pkgimg.Manifest) string {
	mode := strings.ToLower(strings.TrimSpace(manifest.Security.BootMode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(manifest.RestoreHints.ExpectedFirmware))
	}
	return mode
}

// resolveCasePath resuelve una ruta componente a componente ignorando
// mayúsculas/minúsculas, como hace la FAT de la ESP.
func resolveCasePath(root string, parts []string) (string, bool) {
	cur := root
	for _, p := range parts {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return "", false
		}
		matched := ""
		for _, e := range entries {
			if strings.EqualFold(e.Name(), p) {
				matched = e.Name()
				break
			}
		}
		if matched == "" {
			return "", false
		}
		cur = filepath.Join(cur, matched)
	}
	if _, err := os.Stat(cur); errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	return cur, true
}

// fixUEFIBoot asegura que el firmware UEFI del equipo restaurado tiene una
// entrada de arranque que apunta al cargador que realmente existe en la ESP.
func fixUEFIBoot(ctx context.Context, dev string, disk pkgimg.Disk, manifest pkgimg.Manifest, warn func(string)) {
	if warn == nil {
		warn = func(string) {}
	}
	if _, err := os.Stat(efiFirmwarePath); err != nil {
		if manifestBootMode(manifest) == "uefi" {
			warn("warning: the source image was UEFI but this machine booted in BIOS/Legacy mode; enable UEFI in the firmware so the restored system boots")
		}
		return
	}
	if _, err := exec.LookPath("efibootmgr"); err != nil {
		return
	}
	if manifestBootMode(manifest) == "bios" {
		return
	}
	partNum, esp, ok := espPartition(disk)
	if !ok {
		return
	}

	hint := strings.ToLower(manifest.Host.OSVersion + " " + manifest.Host.Hostname)
	windows := strings.EqualFold(manifest.Host.OSFamily, "windows")
	mnt, cleanup, merr := mountESPFunc(ctx, dev, esp, false)
	mounted := merr == nil
	var loader espLoader
	found := false
	if mounted {
		defer cleanup()
		loader, found = detectESPLoader(mnt, hint)
	} else {
		warn(fmt.Sprintf("warning: could not inspect the ESP of %s (%v)", dev, merr))
	}
	if !found {
		if !windows {
			// Copiar grub a \EFI\BOOT rompería el prefix compilado y la cadena
			// Secure Boot: mejor no arrancar «a medias» y decirlo claro.
			warn(fmt.Sprintf("warning: no EFI loader found on the ESP of %s; register the entry manually with: efibootmgr --create --disk %s --part %d --label '<distro>' --loader '\\EFI\\<distro>\\grubx64.efi'",
				dev, dev, partNum))
			return
		}
		// Windows: bootmgfw.efi es la ruta estándar incluso si no se pudo montar.
		loader = espLoader{
			Path: `\EFI\Microsoft\Boot\bootmgfw.efi`, Vendor: "Microsoft",
			Label: "Windows Boot Manager", Kind: "windows", Score: 100,
		}
		found = true
	}

	out, err := execCmd(ctx, 10*time.Second, "efibootmgr", "-v")
	if err != nil {
		out, err = execCmd(ctx, 10*time.Second, "efibootmgr")
	}
	if err != nil {
		warn(fmt.Sprintf("warning: could not read the UEFI NVRAM (%v); attempting to create the entry anyway", err))
	}
	order, entries := parseEfibootmgrVerbose(out)
	if len(order) == 0 && err != nil {
		// Sin NVRAM legible no merece la pena crear una entrada que el
		// firmware no va a poder mantener.
		return
	}
	want := normalizeESPPath(loader.Path)
	for _, e := range entries {
		if normalizeESPPath(e.Loader) == want {
			return // ya existe una entrada que apunta a este cargador
		}
	}

	num, cerr := createUEFIEntry(ctx, dev, partNum, loader.Path, loader.Label)
	if cerr != nil {
		warn(fmt.Sprintf("warning: could not register UEFI entry %q on %s (%v); the board will use the ESP fallback loader", loader.Label, dev, cerr))
		return
	}

	// Si ninguna entrada previa apuntaba a un cargador de esta misma ESP, el
	// disco no tenía arranque registrado: se pone la nueva la primera para que
	// el equipo arranque sin pulsar F12. Si ya había, se respeta el orden.
	hasEntryForThisESP := false
	for _, e := range entries {
		if mounted && espLoaderPresent(mnt, e.Loader) {
			hasEntryForThisESP = true
			break
		}
	}
	if num != "" && mounted && !hasEntryForThisESP {
		if berr := prependBootOrder(ctx, num); berr != nil {
			warn(fmt.Sprintf("warning: entry %s created but could not put it first in BootOrder (%v)", num, berr))
		}
	}
}

// espBootDir devuelve (creándolo si hace falta) EFI/Boot respetando la
// capitalización real de los directorios existentes en la ESP.
func espBootDir(mnt string) (string, error) {
	efi, ok := resolveCasePath(mnt, []string{"EFI"})
	if !ok {
		efi = filepath.Join(mnt, "EFI")
	}
	boot, ok := resolveCasePath(efi, []string{"Boot"})
	if !ok {
		boot = filepath.Join(efi, "Boot")
	}
	if err := os.MkdirAll(boot, 0o755); err != nil {
		return "", err
	}
	return boot, nil
}

func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// writeESPFallbackLoader deja un cargador en la ruta removible EFI/Boot para
// que firmware sin NVRAM (OVMF de una VM nueva, placas tras resetear CMOS)
// arranque. Para shim o grub copia también los ficheros hermanos que esperan
// en su propio directorio (grubx64.efi y el stub grub.cfg de Ubuntu/Debian).
func writeESPFallbackLoader(mnt string, loader espLoader) error {
	if loader.Kind == "fallback" {
		return nil
	}
	src := filepath.Join(mnt, filepath.FromSlash(strings.ReplaceAll(loader.Path, "\\", "/")))
	if resolved, ok := resolveCasePath(mnt, splitESPPath(loader.Path)); ok {
		src = resolved
	}
	if _, err := os.Stat(src); err != nil {
		return err
	}
	bootDir, err := espBootDir(mnt)
	if err != nil {
		return err
	}
	dstBoot := filepath.Join(bootDir, "bootx64.efi")
	if existing, ok := resolveCasePath(bootDir, []string{"bootx64.efi"}); ok {
		dstBoot = existing
	}
	if filepath.Clean(src) != filepath.Clean(dstBoot) {
		if err := copyFile(dstBoot, src); err != nil {
			return err
		}
	}
	srcDir := filepath.Dir(src)
	copyCompanion := func(fileName string) error {
		companionSrc, ok := resolveCasePath(srcDir, []string{fileName})
		if !ok {
			return nil
		}
		companionDst := filepath.Join(bootDir, fileName)
		if existing, ok := resolveCasePath(bootDir, []string{fileName}); ok {
			companionDst = existing
		}
		if filepath.Clean(companionSrc) == filepath.Clean(companionDst) {
			return nil
		}
		return copyFile(companionDst, companionSrc)
	}
	if loader.Kind == "shim" {
		if err := copyCompanion("grubx64.efi"); err != nil {
			return err
		}
		if err := copyCompanion("grub.cfg"); err != nil {
			return err
		}
	} else if loader.Kind == "grub" {
		if err := copyCompanion("grub.cfg"); err != nil {
			return err
		}
	}
	return nil
}

// ensureESPFallbackLoader garantiza EFI/Boot/bootx64.efi en una ESP montada,
// copiando EFI/Microsoft/Boot/bootmgfw.efi si existe (imágenes Windows).
func ensureESPFallbackLoader(espMount string) error {
	msBoot, ok := resolveCasePath(espMount, []string{"EFI", "Microsoft", "Boot", "bootmgfw.efi"})
	if !ok {
		return nil
	}
	bootDir, err := espBootDir(espMount)
	if err != nil {
		return err
	}
	dstBoot := filepath.Join(bootDir, "bootx64.efi")
	if existing, ok := resolveCasePath(bootDir, []string{"bootx64.efi"}); ok {
		dstBoot = existing
	}
	if filepath.Clean(msBoot) == filepath.Clean(dstBoot) {
		return nil
	}
	return copyFile(dstBoot, msBoot)
}

// finalizeESPForVM prepara la ESP de un disco virtual de Proxmox: OVMF arranca
// sin entradas NVRAM previas desde EFI/Boot/bootx64.efi, así que se sincroniza
// siempre allí el cargador principal detectado (p. ej. bootmgfw.efi actualizado
// en Windows o shimx64.efi + grubx64.efi + grub.cfg en Ubuntu/Debian/RHEL,
// incluso cuando ya existía un EFI/Boot/bootx64.efi incompleto o desfasado).
func finalizeESPForVM(ctx context.Context, dev string, disk pkgimg.Disk, manifest pkgimg.Manifest, warn func(string)) {
	if warn == nil {
		warn = func(string) {}
	}
	if manifestBootMode(manifest) == "bios" {
		return
	}
	_, esp, ok := espPartition(disk)
	if !ok {
		return
	}
	mnt, cleanup, err := mountESPFunc(ctx, dev, esp, true)
	if err != nil {
		warn(fmt.Sprintf("warning: could not mount the virtual disk ESP (%v); the VM may not boot", err))
		return
	}
	defer cleanup()

	loader, found := detectESPLoader(mnt, strings.ToLower(manifest.Host.OSVersion))
	if !found {
		if strings.EqualFold(manifest.Host.OSFamily, "windows") {
			if err := ensureESPFallbackLoader(mnt); err != nil {
				warn(fmt.Sprintf("warning: could not copy the Windows fallback loader (%v)", err))
			}
			return
		}
		warn("warning: the restored ESP contains no EFI loader; the VM will not boot until one is installed")
		return
	}
	if loader.Kind == "fallback" {
		return
	}
	if err := writeESPFallbackLoader(mnt, loader); err != nil {
		warn(fmt.Sprintf("warning: could not prepare the EFI fallback loader (%v)", err))
	}
}

// FixUEFIBootForDisk asegura la entrada NVRAM y el cargador de respaldo
// EFI/Boot/bootx64.efi en un disco GPT clonado o restaurado en Linux.
func FixUEFIBootForDisk(ctx context.Context, dev string, disk pkgimg.Disk, warn func(string)) {
	if warn == nil {
		warn = func(string) {}
	}
	fixUEFIBoot(ctx, dev, disk, pkgimg.Manifest{
		Security: pkgimg.Security{BootMode: "uefi"},
	}, warn)
}
