package rescue

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/version"
)

// ErrDropToShell indica al script lanzador de la ISO que el operador pidió abrir
// una consola interactiva en lugar de reiniciar el asistente.
var ErrDropToShell = errors.New("salir a consola de diagnóstico")

// Options configura la ejecución de `bdr-agent rescue`.
type Options struct {
	ServerURL   string
	Code        string
	DiskMap     string // formato: 0=/dev/nvme0n1,1=/dev/sda
	NetBirdKey  string // setup key de NetBird: une el live a la malla antes de canjear
	NTPServer   string // servidor NTP (bdr.ntp=): sincroniza el reloj antes de operar
	InsecureTLS bool
	Yes         bool
	NoVerify    bool
	In          io.Reader
	Out         io.Writer
}

type rescueContextData struct {
	ServerURL    string
	SessionToken string
	SourceHost   string
	ManifestKey  string
	Manifest     pkgimg.Manifest
	Credentials  contracts.RepositoryCredentials
}

// Run ejecuta el asistente de rescate bare-metal (interactivo o automatizado).
func Run(ctx context.Context, opts Options) error {
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	kparams := ReadKernelCmdline()
	if opts.ServerURL == "" {
		opts.ServerURL = kparams.ServerURL
	}
	if opts.Code == "" {
		opts.Code = kparams.Code
	}
	if opts.DiskMap == "" {
		opts.DiskMap = kparams.DiskMap
	}
	if !opts.InsecureTLS && kparams.InsecureTLS {
		opts.InsecureTLS = true
	}
	if !opts.Yes && kparams.AutoConfirm {
		opts.Yes = true
	}
	if opts.NetBirdKey == "" {
		opts.NetBirdKey = kparams.NetBirdKey
	}
	if opts.NTPServer == "" {
		opts.NTPServer = kparams.NTPServer
	}

	reader := bufio.NewReader(opts.In)
	printBanner(opts.Out)

	// Reloj: S3 rechaza las peticiones con más de 15 min de desfase. Con
	// bdr.ntp= se sincroniza aquí; sin él, si el RTC está sin poner se
	// intenta el pool público, y en todo caso antes de canjear el código se
	// sincroniza con la hora del propio servidor BDR (redes sin NTP).
	if opts.NTPServer != "" {
		if err := SyncClockFromNTP(ctx, opts.NTPServer, opts.Out); err != nil {
			fmt.Fprintf(opts.Out, "  [!] NTP (%s): %v\n", opts.NTPServer, err)
		}
	} else if st := ClockNow(); st.Implausible {
		if err := SyncClockFromNTP(ctx, ntpDefaultPool, opts.Out); err != nil {
			fmt.Fprintf(opts.Out, "  [!] Reloj sin ajustar (%s) y sin NTP alcanzable: %v\n", st.Now.UTC().Format("2006-01-02 15:04:05"), err)
		}
	}

	// Con setup key (opción 4 del menú o bdr.netbird_key= en la cmdline) el
	// live se une a la malla ANTES de canjear: así bdr.server puede ser el
	// nombre NetBird del servidor, que solo resuelve dentro de la malla.
	if opts.NetBirdKey != "" {
		st, nbErr := JoinNetBird(ctx, opts.NetBirdKey, opts.Out)
		switch {
		case nbErr != nil && opts.Yes:
			return fmt.Errorf("unirse a NetBird: %w", nbErr)
		case nbErr != nil:
			fmt.Fprintf(opts.Out, "\n  [ERROR] unirse a NetBird: %v\n\n", nbErr)
		default:
			printNetBirdStatus(opts.Out, st)
		}
	}
	if st, err := QueryNetBird(ctx); err == nil && st.Connected() {
		// Tras unirse, el daemon de NetBird tarda unos segundos en refrescar
		// el resolver: sin esperar, el primer intento falla por DNS en frío.
		if host := hostOfURL(opts.ServerURL); host != "" {
			if werr := waitResolvable(ctx, host, netbirdDNSWait); werr != nil && opts.Yes {
				return werr
			}
		}
	}

	var rdata *rescueContextData
	var err error
	if opts.ServerURL != "" && opts.Code != "" {
		rdata, err = redeemAssistedSession(ctx, reader, opts.Out, opts.ServerURL, opts.Code, opts.InsecureTLS, !opts.Yes)
		if err != nil {
			return err
		}
	} else {
		rdata, err = interactiveMainMenu(ctx, reader, opts.Out, opts)
		if err != nil {
			return err
		}
	}

	printManifestSummary(opts.Out, rdata)

	targets, err := resolveDiskTargets(reader, opts.Out, rdata.Manifest, opts.DiskMap, opts.Yes)
	if err != nil {
		return err
	}

	if !opts.Yes {
		fmt.Fprintln(opts.Out)
		fmt.Fprintln(opts.Out, "  ╔══════════════════════════════════════════════════════════════════╗")
		fmt.Fprintln(opts.Out, "  ║  ATENCIÓN: OPERACIÓN DESTRUCTIVA                                 ║")
		fmt.Fprintln(opts.Out, "  ║  Se sobrescribirán íntegramente los siguientes discos físicos:   ║")
		for _, t := range targets {
			fmt.Fprintf(opts.Out, "  ║    • Disco %d  ──►  %-44s ║\n", t.DiskIndex, t.TargetPath)
		}
		fmt.Fprintln(opts.Out, "  ╚══════════════════════════════════════════════════════════════════╝")
		ans := promptLine(reader, opts.Out, "\n  Escribe RESTAURAR en mayúsculas para comenzar (o pulsa Enter para cancelar): ")
		if strings.TrimSpace(ans) != "RESTAURAR" {
			return fmt.Errorf("operación cancelada por el operador")
		}
	}

	fmt.Fprintln(opts.Out)
	if !opts.NoVerify {
		fmt.Fprintln(opts.Out, "  [i] Verificación SHA-256 física activada: pulsa ESC para omitirla (durante la escritura o la verificación).")
	}
	start := time.Now()
	lastPrint := time.Time{}
	lastPhase := ""

	// ESC durante la restauración omite la verificación SHA-256 (también si se
	// pulsa durante la escritura, antes de que empiece). El vigilante pone el
	// terminal en modo no canónico; se restaura antes de cualquier prompt.
	skipWatcher, stopSkipWatcher := startSkipKeyWatcher(opts.In)
	defer stopSkipWatcher()
	var verifySkipped atomic.Bool
	skipAnnounced := false

	restoreErr := jobs.RestoreBareMetal(ctx, jobs.BareMetalRestoreOptions{
		Credentials: &rdata.Credentials,
		Manifest:    rdata.Manifest,
		Targets:     targets,
		Verify:      !opts.NoVerify,
		SkipVerify:  skipWatcher.Requested,
		VerifySkipped: func(int) {
			verifySkipped.Store(true)
		},
		FixBoot: runtime.GOOS == "linux",
		Progress: func(p jobs.BareMetalProgress) {
			if !opts.NoVerify && !skipAnnounced && skipWatcher.Requested() {
				skipAnnounced = true
				fmt.Fprintln(opts.Out)
				fmt.Fprintln(opts.Out, "  [!] ESC: se omitirá la verificación SHA-256.")
			}
			now := time.Now()
			if p.Phase != lastPhase {
				if lastPhase != "" {
					fmt.Fprintln(opts.Out)
				}
				lastPhase = p.Phase
			}
			if now.Sub(lastPrint) < 250*time.Millisecond && p.BytesDone < p.BytesTotal && p.SegmentDone < p.SegmentTotal {
				return
			}
			lastPrint = now
			renderProgress(opts.Out, p, now.Sub(start))
		},
		Warn: func(msg string) {
			fmt.Fprintf(opts.Out, "\n  [!] %s\n", msg)
		},
	})
	stopSkipWatcher()
	fmt.Fprintln(opts.Out)

	var diskPaths []string
	for _, t := range targets {
		diskPaths = append(diskPaths, t.TargetPath)
	}
	durationSecs := int64(time.Since(start).Seconds())

	if rdata.ServerURL != "" && rdata.SessionToken != "" {
		status := "succeeded"
		errMsg := ""
		if restoreErr != nil {
			status = "failed"
			errMsg = restoreErr.Error()
		}
		_ = reportCompletion(ctx, rdata.ServerURL, rdata.SessionToken, opts.InsecureTLS, contracts.RescueCompleteRequest{
			Status:       status,
			TargetDisks:  diskPaths,
			DurationSecs: durationSecs,
			ErrorMessage: errMsg,
		})
	}

	if restoreErr != nil {
		return restoreErr
	}

	fmt.Fprintln(opts.Out, "  ════════════════════════════════════════════════════════════════════")
	switch {
	case opts.NoVerify:
		fmt.Fprintf(opts.Out, "  ✓ RESTAURACIÓN COMPLETADA EN %s (verificación SHA-256 desactivada con --no-verify)\n", time.Since(start).Round(time.Second))
		fmt.Fprintln(opts.Out, "    El disco se escribió y sincronizó, pero no se releyó para comprobar el SHA-256.")
	case verifySkipped.Load():
		fmt.Fprintf(opts.Out, "  ✓ RESTAURACIÓN COMPLETADA EN %s (verificación SHA-256 omitida por el operador)\n", time.Since(start).Round(time.Second))
		fmt.Fprintln(opts.Out, "    El disco se escribió y sincronizó, pero no se releyó para comprobar el SHA-256.")
	default:
		fmt.Fprintf(opts.Out, "  ✓ RESTAURACIÓN COMPLETADA Y VERIFICADA EN %s\n", time.Since(start).Round(time.Second))
	}
	fmt.Fprintln(opts.Out, "    Retira el pendrive USB o desmonta la ISO virtual antes de arrancar.")
	fmt.Fprintln(opts.Out, "  ════════════════════════════════════════════════════════════════════")

	if !opts.Yes && runtime.GOOS == "linux" {
		choice := promptLine(reader, opts.Out, "\n  ¿Reiniciar el equipo ahora? [S/n]: ")
		c := strings.ToLower(strings.TrimSpace(choice))
		if c == "" || c == "s" || c == "si" || c == "sí" || c == "y" || c == "yes" {
			fmt.Fprintln(opts.Out, "  Reiniciando el sistema...")
			_ = exec.Command("sync").Run()
			_ = exec.Command("reboot").Run()
		}
	}
	return nil
}

func printBanner(out io.Writer) {
	fw := strings.ToUpper(CurrentFirmwareMode())
	nets := ActiveNetworkSummary()
	netLine := "sin IP activa (usa opción 3 para configurar red)"
	if len(nets) > 0 {
		netLine = strings.Join(nets, " | ")
	}
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  ╔══════════════════════════════════════════════════════════════════╗")
	fmt.Fprintf(out, "  ║  BDR RESCUE ENVIRONMENT · v%-37s ║\n", version.Version)
	fmt.Fprintln(out, "  ║  Recuperación Bare-Metal de Equipos Completos (BIOS / UEFI)      ║")
	fmt.Fprintln(out, "  ╚══════════════════════════════════════════════════════════════════╝")
	fmt.Fprintf(out, "  Firmware actual : %s\n", fw)
	fmt.Fprintf(out, "  Red detectada   : %s\n", netLine)
	fmt.Fprintf(out, "  Hora (UTC)      : %s\n", clockSummary())
	if NetBirdAvailable() {
		fmt.Fprintf(out, "  NetBird         : %s\n", netbirdSummary())
	}
	fmt.Fprintln(out, "")
}

func interactiveMainMenu(ctx context.Context, reader *bufio.Reader, out io.Writer, opts Options) (*rescueContextData, error) {
	for {
		fmt.Fprintln(out, "  Selecciona el modo de recuperación:")
		fmt.Fprintln(out, "    [1] Con código de rescate del panel BDR (Recomendado)")
		fmt.Fprintln(out, "    [2] Modo autónomo Break-Glass (Conectar directo a S3 / SMB / USB sin servidor)")
		fmt.Fprintln(out, "    [3] Configurar interfaz de red (DHCP / IP estática)")
		fmt.Fprintln(out, "    [4] Conectar a NetBird con setup key (servidor solo alcanzable por la malla)")
		fmt.Fprintln(out, "    [5] Sincronizar reloj (NTP · hora del servidor BDR · manual)")
		fmt.Fprintln(out, "    [6] Abrir consola de diagnóstico (shell root)")
		choice := strings.TrimSpace(promptLine(reader, out, "\n  Opción [1]: "))
		if choice == "" {
			choice = "1"
		}
		switch choice {
		case "1":
			srv := opts.ServerURL
			if srv == "" {
				srv = strings.TrimSpace(promptLine(reader, out, "  URL del servidor BDR (ej. https://bdr.empresa.local): "))
			}
			if srv == "" {
				fmt.Fprintln(out, "  [!] Indica la URL del servidor.")
				continue
			}
			if !strings.Contains(srv, "://") {
				srv = "https://" + srv
			}
			// Un nombre *.netbird.cloud solo resuelve dentro de la malla:
			// avisar antes de quemar el intento (el canje no consume el
			// código si no llega al servidor, pero es un viaje inútil).
			if strings.HasSuffix(strings.ToLower(hostOfURL(srv)), ".netbird.cloud") {
				if st, err := QueryNetBird(ctx); err != nil || !st.Connected() {
					fmt.Fprintln(out, "  [!] Ese servidor se resuelve por NetBird: conéctate primero con la opción 4.")
				}
			}
			code := opts.Code
			if code == "" {
				code = strings.TrimSpace(promptLine(reader, out, "  Código de rescate (BDR-XXXX-XXXX-XXXX): "))
			}
			if code == "" {
				fmt.Fprintln(out, "  [!] Indica el código generado desde Puntos de recuperación.")
				continue
			}
			rdata, err := redeemAssistedSession(ctx, reader, out, srv, code, opts.InsecureTLS, true)
			if err != nil {
				fmt.Fprintf(out, "\n  [ERROR] %v\n\n", err)
				opts.Code = ""
				continue
			}
			return rdata, nil

		case "2":
			rdata, err := interactiveBreakGlass(ctx, reader, out)
			if err != nil {
				fmt.Fprintf(out, "\n  [ERROR] %v\n\n", err)
				continue
			}
			return rdata, nil

		case "3":
			interactiveNetworkSetup(reader, out)
			printBanner(out)

		case "4":
			interactiveNetBirdSetup(ctx, reader, out)
			printBanner(out)

		case "5":
			interactiveClockSetup(ctx, reader, out, opts)
			printBanner(out)

		case "6", "q", "exit", "shell":
			return nil, ErrDropToShell

		default:
			fmt.Fprintln(out, "  Opción no válida.")
		}
	}
}

func redeemAssistedSession(
	ctx context.Context,
	reader *bufio.Reader,
	out io.Writer,
	serverURL, code string,
	insecureTLS, allowInteractiveTLSPrompt bool,
) (*rescueContextData, error) {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	hostname, _ := os.Hostname()
	payload, _ := json.Marshal(contracts.RescueSessionRequest{
		Code:     code,
		Hostname: hostname,
	})

	// S3 firma las peticiones con la hora local y rechaza desfases > 15 min:
	// antes de nada se ajusta el reloj con la Date del servidor (en redes sin
	// NTP es la única fuente fiable, y el servidor tiene que ser alcanzable
	// de todos modos). Un fallo aquí no bloquea: el canje dará su propio
	// error si el servidor no responde.
	_, _ = SyncClockFromHTTP(ctx, base, out)

	doReq := func(skipVerify bool) (*http.Response, error) {
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				InsecureSkipVerify: skipVerify,
			},
		}
		client := &http.Client{Transport: tr, Timeout: 60 * time.Second}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/rescue/session", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return client.Do(req)
	}

	fmt.Fprintf(out, "  Conectando con %s...\n", base)
	resp, err := doReq(insecureTLS)
	if err != nil && !insecureTLS && allowInteractiveTLSPrompt && strings.Contains(strings.ToLower(err.Error()), "certificate") {
		fmt.Fprintf(out, "  [!] Certificado TLS no reconocido por CA pública (%v).\n", err)
		ans := strings.ToLower(strings.TrimSpace(promptLine(reader, out, "  ¿Confiar en este servidor TLS para esta sesión local? [s/N]: ")))
		if ans == "s" || ans == "si" || ans == "sí" || ans == "y" || ans == "yes" {
			insecureTLS = true
			resp, err = doReq(true)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("conectar al servidor BDR: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode != http.StatusOK {
		var prob struct {
			Detail string `json:"detail"`
			Title  string `json:"title"`
		}
		_ = json.Unmarshal(body, &prob)
		msg := prob.Detail
		if msg == "" {
			msg = prob.Title
		}
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return nil, fmt.Errorf("servidor respondió %d: %s", resp.StatusCode, msg)
	}

	var sess contracts.RescueSessionResponse
	if err := json.Unmarshal(body, &sess); err != nil {
		return nil, fmt.Errorf("respuesta inválida del servidor: %w", err)
	}
	// El servidor rellena agent_id de los manifiestos legados antes de
	// entregarlos, pero una ISO nueva también debe canjear contra servidores
	// antiguos que no lo hacen.
	manifest, err := pkgimg.UnManifestForRestore(sess.ManifestRaw)
	if err != nil {
		return nil, fmt.Errorf("manifiesto inválido: %w", err)
	}
	return &rescueContextData{
		ServerURL:    base,
		SessionToken: sess.SessionToken,
		SourceHost:   sess.SourceHost,
		ManifestKey:  sess.ManifestKey,
		Manifest:     *manifest,
		Credentials:  sess.Credentials,
	}, nil
}

func interactiveBreakGlass(ctx context.Context, reader *bufio.Reader, out io.Writer) (*rescueContextData, error) {
	fmt.Fprintln(out, "\n  ── Modo Break-Glass (sin plano de control) ──")
	fmt.Fprintln(out, "    [1] Almacenamiento S3 / MinIO / Hetzner / Wasabi / AWS")
	fmt.Fprintln(out, "    [2] Recurso compartido SMB / NAS (//servidor/recurso)")
	fmt.Fprintln(out, "    [3] Carpeta local o disco USB montado (/mnt/usb)")
	kindChoice := strings.TrimSpace(promptLine(reader, out, "  Tipo de almacenamiento [1]: "))
	if kindChoice == "" {
		kindChoice = "1"
	}

	var creds contracts.RepositoryCredentials
	switch kindChoice {
	case "1":
		creds.Kind = contracts.RepoKindS3
		ep := strings.TrimSpace(promptLine(reader, out, "  Endpoint S3 (ej. s3.eu-central-1.amazonaws.com o 10.0.0.5:9000): "))
		if strings.HasPrefix(ep, "http://") {
			creds.NoTLS = true
			ep = strings.TrimPrefix(ep, "http://")
		} else {
			ep = strings.TrimPrefix(ep, "https://")
		}
		creds.Endpoint = strings.TrimRight(ep, "/")
		creds.Bucket = strings.TrimSpace(promptLine(reader, out, "  Bucket: "))
		creds.Prefix = strings.Trim(strings.TrimSpace(promptLine(reader, out, "  Prefijo opcional (Enter si vacío): ")), "/")
		creds.Region = strings.TrimSpace(promptLine(reader, out, "  Región opcional (Enter para auto-detectar): "))
		if creds.Region == "" {
			creds.Region = contracts.DetectS3Region(creds.Endpoint)
		}
		creds.AccessKey = strings.TrimSpace(promptLine(reader, out, "  Access Key: "))
		creds.SecretKey = strings.TrimSpace(promptLine(reader, out, "  Secret Key: "))
		if !creds.NoTLS {
			tlsAns := strings.ToLower(strings.TrimSpace(promptLine(reader, out, "  ¿Usar HTTPS/TLS? [S/n]: ")))
			if tlsAns == "n" || tlsAns == "no" {
				creds.NoTLS = true
			}
		}
	case "2":
		creds.Kind = contracts.RepoKindFilesystem
		smbPath := strings.TrimSpace(promptLine(reader, out, "  Ruta SMB (ej. //192.168.1.10/backups): "))
		creds.Path = contracts.NormalizeSMBPath(smbPath)
		creds.SMBUser = strings.TrimSpace(promptLine(reader, out, "  Usuario SMB: "))
		creds.SMBPassword = strings.TrimSpace(promptLine(reader, out, "  Contraseña SMB: "))
		creds.SMBDomain = strings.TrimSpace(promptLine(reader, out, "  Dominio SMB (opcional): "))
	case "3":
		creds.Kind = contracts.RepoKindFilesystem
		creds.Path = strings.TrimSpace(promptLine(reader, out, "  Ruta local o punto de montaje (ej. /mnt/usb): "))
	default:
		return nil, fmt.Errorf("tipo de almacenamiento no válido")
	}

	fmt.Fprintln(out, "  Buscando puntos de recuperación de imagen en el destino...")
	items, err := jobs.DiscoverStorageManifests(ctx, &creds)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no se encontraron manifiestos de imagen (manifest-*.json) en ese destino")
	}

	fmt.Fprintln(out, "\n  Imágenes encontradas:")
	limit := len(items)
	if limit > 25 {
		limit = 25
	}
	for i := 0; i < limit; i++ {
		m := items[i].Manifest
		var total int64
		for _, d := range m.Disks {
			total += d.TotalBytes
		}
		fmt.Fprintf(out, "    [%d] %-20s · %-8s · %s · %d disco(s) (%s)\n",
			i+1, m.Host.Hostname, m.Host.OSFamily, m.CapturedAt, len(m.Disks), humanBytes(total))
	}
	selStr := strings.TrimSpace(promptLine(reader, out, fmt.Sprintf("\n  Elige imagen [1-%d] (por defecto 1): ", limit)))
	idx := 1
	if selStr != "" {
		v, perr := strconv.Atoi(selStr)
		if perr != nil || v < 1 || v > limit {
			return nil, fmt.Errorf("selección fuera de rango")
		}
		idx = v
	}
	chosen := items[idx-1]
	return &rescueContextData{
		SourceHost:  chosen.Manifest.Host.Hostname,
		ManifestKey: chosen.ManifestKey,
		Manifest:    chosen.Manifest,
		Credentials: creds,
	}, nil
}

func interactiveNetworkSetup(reader *bufio.Reader, out io.Writer) {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(out, "  Configuración de red interactiva solo disponible en Linux Live.")
		return
	}
	fmt.Fprintln(out, "\n  ── Configuración de Red ──")
	ifaces, _ := net.Interfaces()
	var names []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		names = append(names, iface.Name)
		fmt.Fprintf(out, "    • %s (MAC %s)\n", iface.Name, iface.HardwareAddr)
	}
	if len(names) == 0 {
		fmt.Fprintln(out, "  [!] No se detectaron tarjetas de red.")
		return
	}
	defIface := names[0]
	iface := strings.TrimSpace(promptLine(reader, out, fmt.Sprintf("  Interfaz [%s]: ", defIface)))
	if iface == "" {
		iface = defIface
	}
	mode := strings.TrimSpace(promptLine(reader, out, "  [1] Solicitar DHCP automático  [2] Configurar IP estática [1]: "))
	if mode == "" || mode == "1" {
		_ = exec.Command("ip", "link", "set", iface, "up").Run()
		if _, err := exec.LookPath("udhcpc"); err == nil {
			_ = exec.Command("udhcpc", "-i", iface, "-n", "-q").Run()
		} else if _, err := exec.LookPath("dhclient"); err == nil {
			_ = exec.Command("dhclient", iface).Run()
		}
		return
	}
	cidr := strings.TrimSpace(promptLine(reader, out, "  IP/Máscara CIDR (ej. 192.168.1.50/24): "))
	gw := strings.TrimSpace(promptLine(reader, out, "  Puerta de enlace (ej. 192.168.1.1): "))
	dns := strings.TrimSpace(promptLine(reader, out, "  Servidor DNS [1.1.1.1]: "))
	if dns == "" {
		dns = "1.1.1.1"
	}
	_ = exec.Command("ip", "link", "set", iface, "up").Run()
	_ = exec.Command("ip", "addr", "flush", "dev", iface).Run()
	if cidr != "" {
		_ = exec.Command("ip", "addr", "add", cidr, "dev", iface).Run()
	}
	if gw != "" {
		_ = exec.Command("ip", "route", "replace", "default", "via", gw).Run()
	}
	_ = os.WriteFile("/etc/resolv.conf", []byte("nameserver "+dns+"\n"), 0o644)
}

// interactiveNetBirdSetup une el entorno live a la malla NetBird con una
// setup key (opción 4). La clave se teclea en consola y solo viaja al proceso
// `netbird up` por su entorno.
func interactiveNetBirdSetup(ctx context.Context, reader *bufio.Reader, out io.Writer) {
	if !NetBirdAvailable() {
		fmt.Fprintf(out, "  [!] %v.\n", errNetBirdUnavailable)
		return
	}
	if st, err := QueryNetBird(ctx); err == nil && st.Connected() {
		fmt.Fprintf(out, "  Ya conectado a NetBird: %s", st.IP)
		if st.FQDN != "" {
			fmt.Fprintf(out, " (%s)", st.FQDN)
		}
		fmt.Fprintln(out)
		return
	}
	fmt.Fprintln(out, "\n  ── Conectar a NetBird (setup key) ──")
	fmt.Fprintln(out, "    Crea la clave en app.netbird.io → Setup Keys (mejor de un solo uso y con caducidad corta).")
	fmt.Fprintln(out, "    Si usas IP estática, configúrala antes (opción 3): NetBird gestiona el DNS del sistema.")
	key := strings.TrimSpace(promptLine(reader, out, "  Setup key de NetBird: "))
	if key == "" {
		fmt.Fprintln(out, "  [!] Sin setup key no se puede unir a la malla.")
		return
	}
	st, err := JoinNetBird(ctx, key, out)
	if err != nil {
		fmt.Fprintf(out, "\n  [ERROR] %v\n", err)
		if strings.Contains(err.Error(), netbirdLog) {
			fmt.Fprintln(out, "         Consola (opción 6): bdr-netbird-log para ver la salida del daemon.")
		}
		return
	}
	printNetBirdStatus(out, st)
}

func printManifestSummary(out io.Writer, r *rescueContextData) {
	m := r.Manifest
	fmt.Fprintln(out, "\n  ── Resumen de la Imagen Seleccionada ──")
	host := r.SourceHost
	if host == "" {
		host = m.Host.Hostname
	}
	fmt.Fprintf(out, "  Equipo origen   : %s (%s %s)\n", host, m.Host.OSFamily, m.Host.OSVersion)
	fmt.Fprintf(out, "  Capturada el    : %s\n", m.CapturedAt)
	fmt.Fprintf(out, "  Arranque origen : %s\n", strings.ToUpper(orStr(m.Security.BootMode, "desconocido")))
	for _, d := range m.Disks {
		fmt.Fprintf(out, "  Disco origen #%d : %s · tabla %s · %d particiones\n",
			d.Index, humanBytes(d.TotalBytes), strings.ToUpper(orStr(d.Table, "raw")), len(d.Partitions))
	}
	curFW := CurrentFirmwareMode()
	if (curFW == "bios" || curFW == "uefi") && m.Security.BootMode != "" && !strings.EqualFold(curFW, m.Security.BootMode) {
		fmt.Fprintf(out, "\n  [AVISO] La imagen original es %s pero este equipo arrancó en %s.\n",
			strings.ToUpper(m.Security.BootMode), strings.ToUpper(curFW))
		fmt.Fprintln(out, "          Se recomienda ajustar el modo de arranque en la BIOS/UEFI del equipo nuevo.")
	}
}

func resolveDiskTargets(
	reader *bufio.Reader,
	out io.Writer,
	manifest pkgimg.Manifest,
	diskMapRaw string,
	nonInteractive bool,
) ([]jobs.BareMetalDiskTarget, error) {
	candidates, _ := DiscoverCandidateDisks()
	byPath := map[string]CandidateDisk{}
	for _, c := range candidates {
		byPath[c.Path] = c
	}

	if strings.TrimSpace(diskMapRaw) != "" {
		parsed, err := ParseDiskMap(diskMapRaw)
		if err != nil {
			return nil, err
		}
		var targets []jobs.BareMetalDiskTarget
		for _, d := range manifest.Disks {
			dev, ok := parsed[d.Index]
			if !ok {
				return nil, fmt.Errorf("falta mapeo en --disk-map para el disco %d", d.Index)
			}
			var sz int64
			if c, exists := byPath[dev]; exists {
				if !c.Usable() {
					return nil, fmt.Errorf("el dispositivo %s no puede usarse (%s)", dev, c.BlockedReason)
				}
				sz = c.SizeBytes
			}
			targets = append(targets, jobs.BareMetalDiskTarget{
				DiskIndex:  d.Index,
				TargetPath: dev,
				DeviceSize: sz,
			})
		}
		return targets, nil
	}

	if nonInteractive {
		return nil, fmt.Errorf("en modo no interactivo (--yes) debes indicar --disk-map (ej. 0=/dev/nvme0n1)")
	}

	fmt.Fprintln(out, "\n  ── Discos Físicos Detectados en este Equipo ──")
	var usable []CandidateDisk
	for _, c := range candidates {
		status := "DISPONIBLE"
		if !c.Usable() {
			status = "PROTEGIDO (" + c.BlockedReason + ")"
		} else {
			usable = append(usable, c)
		}
		model := c.Model
		if model == "" {
			model = "Disco local"
		}
		fmt.Fprintf(out, "    • %-14s  %-10s  %-26s  [%s]\n",
			c.Path, humanBytes(c.SizeBytes), model, status)
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("no se encontraron discos físicos libres donde restaurar (verifica controladora SATA/NVMe/VirtIO)")
	}

	chosenSet := map[string]bool{}
	var targets []jobs.BareMetalDiskTarget
	for _, d := range manifest.Disks {
		fmt.Fprintf(out, "\n  Selecciona el disco físico destino para el Disco #%d (mínimo %s):\n",
			d.Index, humanBytes(d.TotalBytes))
		var validChoices []CandidateDisk
		for _, c := range usable {
			if chosenSet[c.Path] || c.SizeBytes < d.TotalBytes {
				continue
			}
			validChoices = append(validChoices, c)
		}
		if len(validChoices) == 0 {
			return nil, fmt.Errorf("ningún disco libre tiene capacidad suficiente para el Disco #%d (requiere >= %s)",
				d.Index, humanBytes(d.TotalBytes))
		}
		for i, c := range validChoices {
			fmt.Fprintf(out, "    [%d] %s (%s · %s)\n", i+1, c.Path, humanBytes(c.SizeBytes), orStr(c.Model, "Disco"))
		}
		ans := strings.TrimSpace(promptLine(reader, out, fmt.Sprintf("  Elegir destino para Disco #%d [1]: ", d.Index)))
		sel := 1
		if ans != "" {
			v, err := strconv.Atoi(ans)
			if err != nil || v < 1 || v > len(validChoices) {
				return nil, fmt.Errorf("opción de disco inválida")
			}
			sel = v
		}
		picked := validChoices[sel-1]
		chosenSet[picked.Path] = true
		targets = append(targets, jobs.BareMetalDiskTarget{
			DiskIndex:  d.Index,
			TargetPath: picked.Path,
			DeviceSize: picked.SizeBytes,
		})
	}
	return targets, nil
}

// ParseDiskMap convierte "0=/dev/nvme0n1,1=/dev/sda" (o "/dev/sda" para disco 0) en mapa índice→ruta.
func ParseDiskMap(raw string) (map[int]string, error) {
	out := map[int]string{}
	parts := strings.Split(strings.TrimSpace(raw), ",")
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.Contains(p, "=") {
			if len(parts) == 1 {
				out[0] = p
				return out, nil
			}
			return nil, fmt.Errorf("formato inválido en %q (usa 0=/dev/sda,1=/dev/sdb)", p)
		}
		idxStr, dev, _ := strings.Cut(p, "=")
		idx, err := strconv.Atoi(strings.TrimSpace(idxStr))
		if err != nil || idx < 0 || strings.TrimSpace(dev) == "" {
			return nil, fmt.Errorf("entrada de disco inválida: %q", p)
		}
		out[idx] = strings.TrimSpace(dev)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("mapa de discos vacío")
	}
	return out, nil
}

func reportCompletion(ctx context.Context, serverURL, sessionToken string, insecureTLS bool, reqBody contracts.RescueCompleteRequest) error {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: insecureTLS,
		},
	}
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	b, _ := json.Marshal(reqBody)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(serverURL, "/")+"/api/v1/rescue/complete", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func renderProgress(out io.Writer, p jobs.BareMetalProgress, elapsed time.Duration) {
	switch p.Phase {
	case "writing":
		pct := 0.0
		if p.BytesTotal > 0 {
			pct = float64(p.BytesDone) * 100 / float64(p.BytesTotal)
		}
		speed := ""
		if secs := elapsed.Seconds(); secs > 0.5 && p.BytesDone > 0 {
			mbps := (float64(p.BytesDone) / (1 << 20)) / secs
			speed = fmt.Sprintf(" · %.1f MiB/s", mbps)
		}
		fmt.Fprintf(out, "\r  [Disco %d → %s] Escribiendo %5.1f%% (%s / %s)%s   ",
			p.DiskIndex, p.TargetPath, pct, humanBytes(p.BytesDone), humanBytes(p.BytesTotal), speed)
	case "verifying":
		pct := 0.0
		if p.BytesTotal > 0 {
			pct = float64(p.BytesDone) * 100 / float64(p.BytesTotal)
		}
		fmt.Fprintf(out, "\r  [Disco %d → %s] Verificando SHA-256 físico %5.1f%% (%s / %s)   ",
			p.DiskIndex, p.TargetPath, pct, humanBytes(p.BytesDone), humanBytes(p.BytesTotal))
	case "pruning":
		fmt.Fprintf(out, "\r  [Disco %d → %s] Limpiando rutas excluidas...                      ",
			p.DiskIndex, p.TargetPath)
	case "bootfix":
		fmt.Fprintf(out, "\r  [Disco %d → %s] Ajustando tabla GPT y entradas de arranque UEFI... ",
			p.DiskIndex, p.TargetPath)
	}
}

func promptLine(r *bufio.Reader, out io.Writer, label string) string {
	fmt.Fprint(out, label)
	line, _ := r.ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit && exp < 4; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func orStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// Keep sort referenced cleanly across platforms.
var _ = sort.Strings
