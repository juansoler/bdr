// bdr-agent es el agente de copia de seguridad.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/agent"
	"github.com/juansoler/bdr/apps/agent/internal/client"
	"github.com/juansoler/bdr/apps/agent/internal/config"
	"github.com/juansoler/bdr/apps/agent/internal/identity"
	"github.com/juansoler/bdr/apps/agent/internal/image"
	"github.com/juansoler/bdr/apps/agent/internal/inventory"
	"github.com/juansoler/bdr/apps/agent/internal/jobs"
	"github.com/juansoler/bdr/apps/agent/internal/rescue"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
	"github.com/juansoler/bdr/packages/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "enroll", "register":
		cmdEnroll(os.Args[2:])
	case "run":
		cmdRun(os.Args[2:])
	case "renew-cert":
		cmdRenewCert(os.Args[2:])
	case "status":
		cmdStatus(os.Args[2:])
	case "image-write":
		cmdImageWrite(os.Args[2:])
	case "screenhelper": // interno: helper de sesión Windows (lo lanza el servicio)
		cmdScreenHelper()
	case "service-restart": // interno: helper de autoactualización Windows
		cmdServiceRestart(os.Args[2:])
	case "image-fetch":
		cmdImageFetch(os.Args[2:])
	case "rescue":
		cmdRescue(os.Args[2:])
	case "clone":
		cmdClone(os.Args[2:])
	case "pve":
		cmdPVE(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Println(version.Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `bdr-agent %s

Usage:
  bdr-agent register --server URL --token TOKEN [--data-dir DIR] [--server-fingerprint sha256:HEX]
  bdr-agent enroll   (alias of register)
  bdr-agent run [--data-dir DIR] [--interval 30s] [--inventory-interval 6h]
                [--job-interval 15s] [--kopia-binary PATH] [--kopia-config FILE]
                [--no-selfupdate] [--once]
  bdr-agent renew-cert [--data-dir DIR]
  bdr-agent status [--data-dir DIR]
  bdr-agent rescue [--server URL --code BDR-XXXX-XXXX-XXXX] [--disk-map 0=/dev/nvme0n1]
                   [--insecure-tls] [--yes] [--no-verify] [--netbird-key SETUP_KEY]
                   [--ntp-server NTP_SERVER]
  bdr-agent clone --source /dev/sda --target /dev/sdb
                  [--mode proportional|keep|expand-last] [--allow-source-shrink]
                  [--no-verify] [--yes]
  bdr-agent image-fetch --endpoint E --bucket B --access-key A --secret-key S
                       [--prefix P] [--no-tls] --manifest KEY --dir DIR
  bdr-agent image-write --segments-dir DIR --target DISPOSITIVO [--disk N] [--yes] [--no-verify]
  bdr-agent pve <scan|backup|move|restore> [flags]
  bdr-agent version
`, version.Version)
}

func defaultDataDir() string {
	return filepath.Join(".", "data", "agent")
}

// envNoSelfUpdate reporta si el entorno desactiva la autoactualización
// (BDR_NO_SELFUPDATE=1/true/yes). Los servicios creados por los paquetes
// choco/brew la exportan: en esas instalaciones la fuente de verdad de la
// versión es el gestor de paquetes, nunca el binario.
func envNoSelfUpdate() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BDR_NO_SELFUPDATE"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func cmdEnroll(args []string) {
	fs := flag.NewFlagSet("register", flag.ExitOnError)
	server := fs.String("server", "", "control plane URL (http:// or https://)")
	token := fs.String("token", "", "one-time enrollment token")
	dataDir := fs.String("data-dir", defaultDataDir(), "agent data directory")
	fingerprint := fs.String("server-fingerprint", "", "SHA-256 fingerprint of the server CA (sha256:<hex>)")
	hostnameFlag := fs.String("hostname", "", "hostname to report (defaults to the system one)")
	_ = fs.Parse(args)

	// El token también llega por entorno (BDR_ENROLL_TOKEN): los
	// instaladores lo pasan así para que no aparezca en `ps`.
	if *token == "" {
		*token = strings.TrimSpace(os.Getenv("BDR_ENROLL_TOKEN"))
	}
	if *server == "" || *token == "" {
		fmt.Fprintln(os.Stderr, "missing --server or --token")
		fs.Usage()
		os.Exit(2)
	}

	log := logging.New("info")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	inv, err := inventory.Collect(ctx)
	if err != nil {
		log.Error("could not collect inventory", "error", err.Error())
		os.Exit(1)
	}
	hostname := inv.Hostname
	if *hostnameFlag != "" {
		hostname = *hostnameFlag
	}

	// Generamos clave y CSR aunque el servidor no soporte mTLS: csr_pem es
	// opcional y el servidor lo ignora si no tiene listener de agentes.
	kp, err := identity.GenerateCSR(hostname)
	if err != nil {
		log.Error("could not generate the agent identity", "error", err.Error())
		os.Exit(1)
	}

	if strings.HasPrefix(strings.ToLower(*server), "http://") {
		log.Warn("enrollment uses plain HTTP without TLS; use HTTPS with --server-fingerprint in production")
		if *fingerprint != "" {
			log.Warn("--server-fingerprint is ignored because the URL is not HTTPS")
		}
	}

	c, err := client.NewWithOptions(client.Options{
		BaseURL:           *server,
		ServerFingerprint: *fingerprint,
	})
	if err != nil {
		log.Error("invalid URL", "error", err.Error())
		os.Exit(1)
	}
	resp, err := c.Enroll(ctx, contracts.EnrollRequest{
		Token:        *token,
		Hostname:     hostname,
		OSFamily:     inv.OSFamily,
		OSVersion:    inv.OSVersion,
		Arch:         inv.Arch,
		AgentVersion: version.Version,
		CSRPEM:       string(kp.CSRPEM),
	})
	if err != nil {
		log.Error("enrollment failed", "error", err.Error())
		os.Exit(1)
	}

	hb := resp.HeartbeatSeconds
	if hb <= 0 {
		hb = 30
	}
	cfg := config.Config{
		ServerURL:         *server,
		AgentURL:          resp.AgentURL,
		AgentID:           resp.AgentID,
		APIKey:            resp.APIKey,
		Hostname:          hostname,
		HeartbeatSeconds:  hb,
		EnrolledAt:        time.Now().UTC(),
		ServerFingerprint: resp.ServerFingerprint,
		CertExpiresAt:     resp.CertificateExpiry,
	}

	mtls := resp.CertificatePEM != ""
	if mtls {
		if resp.CAPEM == "" {
			log.Warn("the server issued a certificate but did not send the CA; system roots will be used")
		}
		if err := identity.Save(*dataDir, kp.KeyPEM, []byte(resp.CertificatePEM), []byte(resp.CAPEM)); err != nil {
			log.Error("could not save the mTLS identity", "error", err.Error())
			os.Exit(1)
		}
	} else {
		log.Warn("the server did not issue a client certificate; API key without mTLS will be used")
	}

	if err := config.Save(*dataDir, cfg); err != nil {
		log.Error("could not save the configuration", "error", err.Error())
		os.Exit(1)
	}

	// El inventario inicial se envía ya por el endpoint definitivo (mTLS si
	// el servidor lo anunció).
	if authed, err := newClientFromConfig(cfg, *dataDir, log); err == nil {
		putCtx, putCancel := context.WithTimeout(ctx, 60*time.Second)
		if err := authed.PutInventory(putCtx, inv); err != nil {
			log.Warn("the agent enrolled but the inventory was not sent", "error", err.Error())
		}
		putCancel()
	}

	log.Info("agent enrolled", "agent_id", resp.AgentID, "hostname", hostname, "mtls", mtls)
	printJSON(map[string]any{
		"agent_id":    resp.AgentID,
		"hostname":    hostname,
		"data_dir":    *dataDir,
		"enrolled_at": cfg.EnrolledAt,
		"agent_url":   cfg.AgentURL,
		"mtls":        mtls,
	})
}

func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "agent data directory")
	interval := fs.Duration("interval", 0, "heartbeat interval (defaults to the server one)")
	inventoryInterval := fs.Duration("inventory-interval", 6*time.Hour, "inventory interval")
	jobInterval := fs.Duration("job-interval", 15*time.Second, "job polling interval")
	kopiaBinary := fs.String("kopia-binary", "kopia", "Kopia binary")
	kopiaConfig := fs.String("kopia-config", "", "Kopia configuration file (legacy mode)")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn, error")
	once := fs.Bool("once", false, "run one cycle (heartbeat, inventory and job if any) then exit")
	noSelfUpdate := fs.Bool("no-selfupdate", false, "disable self-update (installs managed by a package manager: choco, brew, deb)")
	_ = fs.Parse(args)

	log := logging.New(*logLevel)
	// En modo servicio de Windows la consola no existe: los logs van a
	// <data-dir>\agent.log.
	if isWindowsService() {
		log = serviceLogger(*dataDir, *logLevel, log)
	}
	// El entorno manda igual que el flag: los servicios de los paquetes
	// (choco, brew) exportan BDR_NO_SELFUPDATE sin tocar la línea de
	// comandos del SCM/systemd.
	if envNoSelfUpdate() {
		*noSelfUpdate = true
	}
	cfg, err := config.Load(*dataDir)
	if err != nil {
		log.Error("configuration unavailable", "error", err.Error())
		os.Exit(1)
	}
	c, err := newClientFromConfig(cfg, *dataDir, log)
	if err != nil {
		log.Error("could not create the control plane client", "error", err.Error())
		os.Exit(1)
	}

	runner := jobs.NewKopiaRunnerWithOptions(jobs.KopiaOptions{
		Binary:           *kopiaBinary,
		LegacyConfigFile: *kopiaConfig,
		DataDir:          *dataDir,
		Log:              log,
	})
	executor := jobs.NewExecutor(runner, log)
	jobs.CleanupOrphanVSSShadows(*dataDir, log)
	imgRunner := jobs.NewImageRunner(*dataDir, log, *kopiaBinary, *kopiaConfig)
	imgRunner.AgentID = cfg.AgentID
	executor.SetImageRunner(imgRunner)
	newVMRunner := func() *jobs.VMRunner {
		vmr := jobs.NewVMRunner(*dataDir, log)
		vmr.AgentID = cfg.AgentID
		return vmr
	}
	executor.SetVMRunner(newVMRunner())
	executor.SetLXCRunner(newVMRunner())
	executor.SetVMwareRunner(jobs.NewVMwareRunner(*dataDir, log))
	executor.SetSQLRunner(jobs.NewSQLMotor())
	executor.SetPGRunner(jobs.NewPGMotor())

	hbInterval := *interval
	leaseWait := 20
	if *once {
		leaseWait = 0
	}
	ag := agent.New(agent.Options{
		Client:            c,
		Config:            cfg,
		DataDir:           *dataDir,
		Log:               log,
		Executor:          executor,
		HeartbeatInterval: hbInterval,
		InventoryInterval: *inventoryInterval,
		JobInterval:       *jobInterval,
		LeaseWaitSeconds:  leaseWait,
		NoSelfUpdate:      *noSelfUpdate,
		RestartSelf:       restartSelf,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("agent running", "agent_id", cfg.AgentID, "endpoint", cfg.Endpoint(), "mtls", isMTLSAvailable(*dataDir), "servicio", isWindowsService())
	if err := runAgentProcess(ctx, ag, *once); err != nil {
		log.Error("the agent exited with an error", "error", err.Error())
		os.Exit(1)
	}
}

// cmdImageWrite despliega una imagen completa en un disco (bare-metal).
// Pensado para ejecutarse desde un entorno live en el equipo destino, tras
// restaurar el snapshot de staging con `kopia restore`.
func cmdImageWrite(args []string) {
	fs := flag.NewFlagSet("image-write", flag.ExitOnError)
	segmentsDir := fs.String("segments-dir", "", "directory with manifest.json and the segments (restored staging)")
	target := fs.String("target", "", "target disk (e.g. /dev/sda or \\\\.\\PhysicalDrive1)")
	diskIdx := fs.Int("disk", -1, "index of the disk to write when the manifest has several disks (e.g. 0)")
	yes := fs.Bool("yes", false, "confirm the destructive write")
	verify := fs.Bool("no-verify", false, "skip SHA-256 verification (not recommended)")
	_ = fs.Parse(args)

	if *segmentsDir == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "missing --segments-dir or --target")
		fs.Usage()
		os.Exit(2)
	}
	if !*yes {
		fmt.Fprintf(os.Stderr, "DANGER: %s will be written over %s (DESTROYS all its contents).\nRe-run the command with --yes to confirm.\n", *segmentsDir, *target)
		os.Exit(2)
	}
	var diskFilter *int
	if *diskIdx >= 0 {
		v := *diskIdx
		diskFilter = &v
	}
	log := logging.New("info")
	start := time.Now()
	log.Info("writing image", "target", *target, "segments", *segmentsDir)
	manifest, err := image.WriteImage(image.WriteOptions{
		SegmentsDir: *segmentsDir,
		Target:      *target,
		DiskIndex:   diskFilter,
		Verify:      !*verify,
		Progress: func(done, total int, bytesDone int64) {
			log.Info("progress", "segmento", fmt.Sprintf("%d/%d", done, total), "bytes", bytesDone)
		},
		Warn: func(msg string) {
			log.Warn(msg)
		},
	})
	if err != nil {
		log.Error("image write failed", "error", err.Error())
		os.Exit(1)
	}
	log.Info("image written", "disks", len(manifest.Disks), "duracion_ms", time.Since(start).Milliseconds())
	fmt.Println("deployment complete: reboot the machine and verify it boots")
}

// cmdRescue inicia el asistente interactivo (o automatizado) de recuperación
// bare-metal en streaming directo al disco. Devuelve código 10 si el operador
// solicita salir al shell de diagnóstico en la ISO.
func cmdRescue(args []string) {
	fs := flag.NewFlagSet("rescue", flag.ExitOnError)
	server := fs.String("server", "", "BDR server URL (e.g. https://bdr.company.local)")
	code := fs.String("code", "", "one-time rescue code (BDR-XXXX-XXXX-XXXX)")
	diskMap := fs.String("disk-map", "", "disk mapping (e.g. 0=/dev/nvme0n1,1=/dev/sda)")
	insecureTLS := fs.Bool("insecure-tls", false, "skip TLS CA verification on isolated networks")
	yes := fs.Bool("yes", false, "confirm destructive restore without prompting (requires --disk-map)")
	noVerify := fs.Bool("no-verify", false, "skip physical SHA-256 re-read after writing")
	netbirdKey := fs.String("netbird-key", "", "NetBird setup key: joins the live environment to the mesh before redeeming (rescue ISO)")
	ntpServer := fs.String("ntp-server", "", "NTP server to adjust the clock before operating (rescue ISO on an isolated network)")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := rescue.Run(ctx, rescue.Options{
		ServerURL:   *server,
		Code:        *code,
		DiskMap:     *diskMap,
		NetBirdKey:  *netbirdKey,
		NTPServer:   *ntpServer,
		InsecureTLS: *insecureTLS,
		Yes:         *yes,
		NoVerify:    *noVerify,
	})
	if errors.Is(err, rescue.ErrDropToShell) {
		os.Exit(10)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n  [ERROR] %v\n", err)
		os.Exit(1)
	}
}

// cmdClone clona un disco físico local (Disco A → Disco B) con preservación
// de esquema, redimensionado proporcional, expansión de la última partición
// o ajuste manual interactivo.
func cmdClone(args []string) {
	fs := flag.NewFlagSet("clone", flag.ExitOnError)
	source := fs.String("source", "", "source physical disk (Disk A, e.g. /dev/sda)")
	target := fs.String("target", "", "target physical disk (Disk B, e.g. /dev/sdb)")
	mode := fs.String("mode", string(rescue.CloneModeProportional), "sizing mode: proportional | keep | expand-last")
	allowSourceShrink := fs.Bool("allow-source-shrink", false, "allow resizing NTFS on the source disk when shrinking")
	noVerify := fs.Bool("no-verify", false, "skip SHA-256 verification after cloning")
	yes := fs.Bool("yes", false, "confirm destructive clone without prompting")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := rescue.RunClone(ctx, rescue.CloneCLIOptions{
		SourcePath:        *source,
		TargetPath:        *target,
		Mode:              rescue.CloneMode(*mode),
		AllowSourceShrink: *allowSourceShrink,
		NoVerify:          *noVerify,
		Yes:               *yes,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n  [ERROR] %v\n", err)
		os.Exit(1)
	}
}

// cmdRenewCert renueva el certificado mTLS bajo demanda: CSR con la clave
// local, firma por el servidor y persistencia. Útil para operación y para
// verificar el ciclo de renovación sin esperar al umbral del heartbeat.
func cmdRenewCert(args []string) {
	fs := flag.NewFlagSet("renew-cert", flag.ExitOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "agent data directory")
	_ = fs.Parse(args)

	cfg, err := config.Load(*dataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	log := logging.New("warn")
	c, err := newClientFromConfig(cfg, *dataDir, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	keyPEM, _, _, err := identity.Load(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "no local mTLS identity: %v\n", err)
		os.Exit(1)
	}
	csrPEM, err := identity.NewCSR(keyPEM, cfg.Hostname)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not create the CSR: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := c.RenewCert(ctx, string(csrPEM))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := identity.Save(*dataDir, keyPEM, []byte(resp.CertificatePEM), []byte(resp.CAPEM)); err != nil {
		fmt.Fprintf(os.Stderr, "could not save the renewed certificate: %v\n", err)
		os.Exit(1)
	}
	cfg.CertExpiresAt = &resp.CertificateExpiry
	if err := config.Save(*dataDir, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "could not update the configuration: %v\n", err)
		os.Exit(1)
	}
	printJSON(map[string]any{"certificate_expires_at": resp.CertificateExpiry})
}

func cmdStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "agent data directory")
	_ = fs.Parse(args)

	cfg, err := config.Load(*dataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	log := logging.New("warn")
	c, err := newClientFromConfig(cfg, *dataDir, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	agentView, err := c.Me(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	printJSON(agentView)
}

// newClientFromConfig crea el cliente usando la identidad mTLS guardada.
// Si no hay certificado local se conserva la huella del servidor como pin.
func newClientFromConfig(cfg config.Config, dataDir string, log *logging.Logger) (*client.Client, error) {
	endpoint := cfg.Endpoint()
	opts := client.Options{BaseURL: endpoint, APIKey: cfg.APIKey}
	keyPEM, certPEM, caPEM, err := identity.Load(dataDir)
	if err == nil {
		opts.KeyPEM, opts.CertPEM, opts.CAPEM = keyPEM, certPEM, caPEM
	} else if cfg.ServerFingerprint != "" && strings.HasPrefix(strings.ToLower(endpoint), "https://") {
		opts.ServerFingerprint = cfg.ServerFingerprint
	}
	c, err := client.NewWithOptions(opts)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(strings.ToLower(endpoint), "http://") {
		log.Warn("plain HTTP connection without TLS; use HTTPS with the server fingerprint in production")
	}
	return c, nil
}

func isMTLSAvailable(dataDir string) bool {
	_, _, _, err := identity.Load(dataDir)
	return err == nil
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
