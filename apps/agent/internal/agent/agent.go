// Package agent implementa el ciclo de ejecución del agente.
package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/client"
	"github.com/juansoler/bdr/apps/agent/internal/config"
	"github.com/juansoler/bdr/apps/agent/internal/identity"
	"github.com/juansoler/bdr/apps/agent/internal/inventory"
	"github.com/juansoler/bdr/apps/agent/internal/jobs"
	"github.com/juansoler/bdr/apps/agent/internal/remoteaccess"
	"github.com/juansoler/bdr/apps/agent/internal/upgrade"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
	"github.com/juansoler/bdr/packages/version"
)

// Options configura el ciclo de ejecución.
type Options struct {
	Client            *client.Client
	Config            config.Config
	DataDir           string
	Log               *logging.Logger
	Executor          *jobs.Executor
	HeartbeatInterval time.Duration
	InventoryInterval time.Duration
	JobInterval       time.Duration
	// LeaseWaitSeconds usa long-poll al pedir jobs (0 en modo --once).
	LeaseWaitSeconds int
	// NoSelfUpdate ignora las ofertas de autoactualización: installs
	// gestionados por un gestor de paquetes (choco, brew, deb) donde la
	// fuente de verdad de la versión es el paquete. También la fuerza el
	// entorno con BDR_NO_SELFUPDATE (lo resuelve el main).
	NoSelfUpdate bool
	// RestartSelf re-ejecuta el proceso con el binario recién reemplazado
	// (no retorna). Lo inyecta el main según plataforma; si es nil, la
	// autoactualización queda deshabilitada.
	RestartSelf func(exe string) error
}

// Agent mantiene el heartbeat y ejecuta los jobs asignados.
type Agent struct {
	client     *client.Client
	dataDir    string
	log        *logging.Logger
	executor   *jobs.Executor
	hbInterval time.Duration
	invEvery   time.Duration
	jobEvery   time.Duration
	leaseWait  int

	cfgMu sync.Mutex
	cfg   config.Config

	restartSelf func(exe string) error

	// noSelfUpdate: ver Options.NoSelfUpdate.
	noSelfUpdate bool

	mu          sync.Mutex
	activeID    string
	activeState string
	cancel      context.CancelFunc

	// Recuperación de endpoint: si el endpoint configurado (AgentURL) lleva
	// varios heartbeats fallidos, se reintenta contra ServerURL (la URL de
	// enrolamiento) para adoptar la URL vigente anunciada por el servidor.
	// Rompe el huevo y gallina del drift de endpoint (p. ej. el nombre de
	// host deja de resolver). Solo toca beat (un solo goroutine).
	hbFailures     int
	nextFallbackAt time.Time
}

// New crea un agente a partir de las opciones.
func New(opts Options) *Agent {
	hb := opts.HeartbeatInterval
	if hb <= 0 {
		hb = time.Duration(opts.Config.HeartbeatSeconds) * time.Second
	}
	if hb <= 0 {
		hb = 30 * time.Second
	}
	if hb < 5*time.Second {
		hb = 5 * time.Second
	}
	inv := opts.InventoryInterval
	if inv <= 0 {
		inv = 6 * time.Hour
	}
	jobEvery := opts.JobInterval
	if jobEvery <= 0 {
		jobEvery = 15 * time.Second
	}
	if jobEvery < 5*time.Second {
		jobEvery = 5 * time.Second
	}
	return &Agent{
		client:       opts.Client,
		dataDir:      opts.DataDir,
		log:          opts.Log,
		executor:     opts.Executor,
		hbInterval:   hb,
		invEvery:     inv,
		jobEvery:     jobEvery,
		leaseWait:    opts.LeaseWaitSeconds,
		cfg:          opts.Config,
		restartSelf:  opts.RestartSelf,
		noSelfUpdate: opts.NoSelfUpdate,
	}
}

// Run arranca el heartbeat y el bucle de jobs hasta que se cancele ctx.
func (a *Agent) Run(ctx context.Context, once bool) error {
	hbCtx, hbCancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.heartbeatLoop(hbCtx)
	}()

	// Canales de terminal y pantalla (outbound): solo en modo servicio, no en --once.
	var chanCancel context.CancelFunc
	if !once {
		termCtx, tCancel := context.WithCancel(ctx)
		scrCtx, sCancel := context.WithCancel(ctx)
		chanCancel = func() { tCancel(); sCancel() }
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.terminalLoop(termCtx)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.screenLoop(scrCtx)
		}()
	}

	a.sendInventory(ctx)

	if once {
		a.runOneJob(ctx)
		hbCancel()
		wg.Wait()
		return nil
	}

	jobTicker := time.NewTicker(a.jobEvery)
	invTicker := time.NewTicker(a.invEvery)
	defer jobTicker.Stop()
	defer invTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			hbCancel()
			if chanCancel != nil {
				chanCancel()
			}
			wg.Wait()
			a.log.Info("agent stopped")
			return nil
		case <-jobTicker.C:
			a.runOneJob(ctx)
		case <-invTicker.C:
			a.sendInventory(ctx)
		}
	}
}

// terminalLoop mantiene el canal WebSocket de terminal remota con el
// servidor: dial, servicio de sesiones y reconexión con espera entre
// intentos. El agente siempre inicia la conexión (outbound mTLS).
func (a *Agent) terminalLoop(ctx context.Context) {
	rt := remoteaccess.NewRuntime(ctx)
	defer rt.Close()

	const (
		retryDelay = 10 * time.Second
		redoDelay  = 3 * time.Second
	)
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := a.httpClient().ConnectTerminal(ctx, "/api/v1/agent/terminal/connect")
		if err != nil {
			a.log.Debug("terminal: canal no disponible, reintentando", "error", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryDelay):
			}
			continue
		}
		a.log.Info("canal de terminal conectado")
		// Bloquea hasta que el canal se cierre; al volver, cierra las
		// sesiones locales (sin canal = sin shell) y reconecta.
		_ = rt.Run(conn)
		a.log.Info("canal de terminal perdido")
		select {
		case <-ctx.Done():
			return
		case <-time.After(redoDelay):
		}
	}
}

// screenLoop mantiene el canal WebSocket de acceso por pantalla (VNC) con el
// servidor: dial, servicio de sesiones y reconexión con espera entre
// intentos. El agente siempre inicia la conexión (outbound mTLS).
func (a *Agent) screenLoop(ctx context.Context) {
	rt := remoteaccess.NewScreenRuntime(ctx, a.log)
	defer rt.Close()

	const (
		retryDelay = 10 * time.Second
		redoDelay  = 3 * time.Second
	)
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := a.httpClient().ConnectScreen(ctx, "/api/v1/agent/screen/connect")
		if err != nil {
			a.log.Debug("screen: channel unavailable, retrying", "error", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryDelay):
			}
			continue
		}
		a.log.Info("screen channel connected")
		// Bloquea hasta que el canal se cierre; al volver, cierra las
		// sesiones locales (sin canal = sin escritorio) y reconecta.
		_ = rt.Run(conn)
		a.log.Info("screen channel lost")
		select {
		case <-ctx.Done():
			return
		case <-time.After(redoDelay):
		}
	}
}

// --- Heartbeat y certificado ---

func (a *Agent) heartbeatLoop(ctx context.Context) {
	a.beat(ctx)
	ticker := time.NewTicker(a.hbInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.beat(ctx)
		}
	}
}

func (a *Agent) beat(ctx context.Context) {
	state, jobID := a.current()
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := a.httpClient().Heartbeat(reqCtx, contracts.HeartbeatRequest{
		AgentVersion: version.Version,
		State:        state,
		CurrentJobID: jobID,
		Capabilities: a.capabilities(),
	})
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("heartbeat fallido", "error", err.Error())
			a.hbFailures++
			a.tryEndpointRecovery(ctx)
		}
		return
	}
	a.hbFailures = 0
	a.log.Debug("heartbeat enviado", "server_time", resp.ServerTime.Format(time.RFC3339), "state", state)
	for _, id := range resp.CancelRequested {
		a.requestCancel(id)
	}
	if resp.CertRenewAfter != nil && time.Now().After(*resp.CertRenewAfter) {
		a.renewCertificate(ctx)
	}
	if u := resp.Upgrade; upgrade.OfferValid(u, version.Version) {
		switch {
		case a.noSelfUpdate:
			// Instalación gestionada por un gestor de paquetes (choco,
			// brew, deb): la versión la actualiza el gestor, no el binario.
			// La oferta se ignora en silencio (el servidor la sigue
			// enviando en cada heartbeat hasta que el agente reporte la
			// versión nueva, que no llegará por esta vía).
			a.log.Debug("self-update skipped: package-managed install",
				"version", u.Version, "forced", u.Force)
		case state == contracts.StateIdle:
			// Libre: se aplica ya (forzada o no).
			if u.Force {
				a.log.Info("self-update forced by the operator", "version", u.Version)
			}
			a.applyUpgrade(ctx, *u)
		case u.Force:
			// Forzada con trabajo en curso: no se interrumpe el job; el
			// próximo heartbeat en idle traerá la oferta de nuevo.
			a.log.Warn("forced self-update postponed: work in progress",
				"version", u.Version, "state", state)
		}
	}
	if resp.AgentURL != "" && resp.AgentURL != a.cfg.Endpoint() {
		a.log.Info("agent: control plane URL updated by the server", "agent_url", resp.AgentURL, "anterior", a.cfg.Endpoint())
		if err := a.updateEndpoint(ctx, resp.AgentURL); err != nil {
			a.log.Warn("could not update the agent URL", "error", err.Error())
		}
	}
}

// tryEndpointRecovery reintenta el heartbeat contra la URL de enrolamiento
// cuando el endpoint configurado lleva varios fallos seguidos. El plano de
// control sirve las mismas rutas de agente en su puerto principal (la API
// key basta, sin mTLS), así que un heartbeat allí devuelve la URL vigente
// del listener de agentes y updateEndpoint la adopta. Caso real: el agente
// apunta a un nombre que dejó de resolver (DNS) y el heartbeat por el
// puerto de control sí llega.
func (a *Agent) tryEndpointRecovery(ctx context.Context) {
	const (
		failuresThreshold = 5
		fallbackCooldown  = 5 * time.Minute
	)
	if a.hbFailures < failuresThreshold {
		return
	}
	// Una vez por ventana: el fallback no debe martillear en cada heartbeat.
	if time.Now().Before(a.nextFallbackAt) {
		return
	}
	a.cfgMu.Lock()
	endpoint := a.cfg.Endpoint()
	serverURL := a.cfg.ServerURL
	apiKey := a.cfg.APIKey
	fingerprint := a.cfg.ServerFingerprint
	a.cfgMu.Unlock()
	if serverURL == "" || serverURL == endpoint {
		return
	}
	a.nextFallbackAt = time.Now().Add(fallbackCooldown)

	opts := client.Options{BaseURL: serverURL, APIKey: apiKey}
	if strings.HasPrefix(strings.ToLower(serverURL), "https://") {
		keyPEM, certPEM, caPEM, err := identity.Load(a.dataDir)
		if err == nil {
			opts.KeyPEM, opts.CertPEM, opts.CAPEM = keyPEM, certPEM, caPEM
		} else if fingerprint != "" {
			opts.ServerFingerprint = fingerprint
		}
	}
	fb, err := client.NewWithOptions(opts)
	if err != nil {
		a.log.Warn("endpoint recovery: invalid enrollment URL", "url", serverURL, "error", err.Error())
		return
	}
	if strings.HasPrefix(strings.ToLower(serverURL), "http://") {
		a.log.Warn("endpoint recovery over plain HTTP: the API key travels in cleartext", "url", serverURL)
	}
	a.log.Warn("unreachable endpoint; retrying heartbeat against the enrollment URL",
		"endpoint", endpoint, "fallback", serverURL)

	state, jobID := a.current()
	fbCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := fb.Heartbeat(fbCtx, contracts.HeartbeatRequest{
		AgentVersion: version.Version,
		State:        state,
		CurrentJobID: jobID,
	})
	if err != nil {
		a.log.Debug("endpoint recovery failed", "url", serverURL, "error", err.Error())
		return
	}
	switch {
	case resp.AgentURL == "":
		a.log.Warn("heartbeat recovered via the enrollment URL, but the server does not announce an agent URL; check the control --agent-url")
	case resp.AgentURL == endpoint:
		a.log.Warn("recovery had no effect: the server still announces the same unreachable endpoint; check its DNS or --agent-url", "endpoint", endpoint)
	default:
		a.log.Info("adopting the agent URL announced by the server", "nueva", resp.AgentURL, "anterior", endpoint)
		if err := a.updateEndpoint(ctx, resp.AgentURL); err != nil {
			a.log.Warn("could not adopt the announced URL", "error", err.Error())
		}
	}
}

// updateEndpoint persiste y aplica la URL del plano de control reportada por
// el servidor (heartbeat). Cubre el drift entre el --agent-url con el que se
// enroló el agente y el actual (p. ej. LAN → NetBird): sin esto el TLS se
// sigue validando contra un host obsoleto y todas las llamadas fallan.
func (a *Agent) updateEndpoint(ctx context.Context, endpoint string) error {
	a.cfgMu.Lock()
	a.cfg.AgentURL = endpoint
	cfg := a.cfg
	a.cfgMu.Unlock()
	if err := config.Save(a.dataDir, cfg); err != nil {
		return err
	}
	keyPEM, certPEM, caPEM, err := identity.Load(a.dataDir)
	if err != nil {
		return err
	}
	opts := client.Options{BaseURL: endpoint, APIKey: cfg.APIKey, CertPEM: certPEM, KeyPEM: keyPEM, CAPEM: caPEM}
	c, err := client.NewWithOptions(opts)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.client = c
	a.mu.Unlock()
	return nil
}

// httpClient devuelve el cliente HTTP activo bajo mutex (seguro frente a
// rotaciones de endpoint en caliente).
func (a *Agent) httpClient() *client.Client {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	return c
}

// applyUpgrade se autoactualiza: descarga, verifica y reemplaza el binario;
// restartSelf gestiona el relevo (re-ejecución Unix; en Windows parada
// limpia del servicio + arranque por el helper service-restart). Un fallo
// aquí solo se registra: el siguiente heartbeat reintenta.
func (a *Agent) applyUpgrade(ctx context.Context, u contracts.AgentUpgrade) {
	if a.restartSelf == nil {
		return
	}
	// URL relativa: se resuelve contra el servidor con el que ya habla el
	// agente (NetBird, LAN…) — el control no necesita --public-url.
	if strings.HasPrefix(u.URL, "/") {
		u.URL = strings.TrimRight(a.cfg.Endpoint(), "/") + u.URL
	}
	a.log.Info("self-update available", "version", u.Version)
	// La URL de la oferta suele ser relativa al listener mTLS del control
	// (https://host:8443): la descarga necesita confiar en la CA del control
	// y presentar el certificado de cliente del agente — el mismo par que
	// usa el heartbeat. Un http.DefaultClient falla la verificación TLS
	// ("tls: failed to verify certificate") y bloqueaba el auto-update.
	hc, err := a.upgradeHTTPClient()
	if err != nil {
		a.log.Warn("self-update failed", "error", err.Error())
		return
	}
	dlCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	if err := upgrade.Replace(dlCtx, a.log, u, a.restartSelf, hc); err != nil {
		a.log.Warn("self-update failed", "error", err.Error())
	}
}

// upgradeHTTPClient construye el cliente de descargas con la CA del control
// y el certificado de cliente del agente. Sin identidad (endpoint en HTTP
// claro) devuelve nil: sirve el cliente por defecto.
func (a *Agent) upgradeHTTPClient() (*http.Client, error) {
	keyPEM, certPEM, caPEM, err := identity.Load(a.dataDir)
	if err != nil || len(caPEM) == 0 {
		if err != nil && len(certPEM) > 0 {
			return nil, fmt.Errorf("agent identity: %w", err)
		}
		return nil, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("the control CA is not valid PEM")
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
	}
	if len(certPEM) > 0 && len(keyPEM) > 0 {
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("agent certificate pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{pair}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &http.Client{Transport: tr}, nil
}

func (a *Agent) renewCertificate(ctx context.Context) {
	keyPEM, _, _, err := identity.Load(a.dataDir)
	if err != nil {
		a.log.Warn("cannot renew the certificate: missing key", "error", err.Error())
		return
	}
	hostname := a.hostname()
	csrPEM, err := identity.NewCSR(keyPEM, hostname)
	if err != nil {
		a.log.Warn("could not create the renewal CSR", "error", err.Error())
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := a.httpClient().RenewCert(reqCtx, string(csrPEM))
	if err != nil {
		a.log.Warn("certificate renewal failed", "error", err.Error())
		return
	}
	if err := identity.Save(a.dataDir, keyPEM, []byte(resp.CertificatePEM), []byte(resp.CAPEM)); err != nil {
		a.log.Error("could not save the renewed certificate", "error", err.Error())
		return
	}
	if err := a.httpClient().SetTLS([]byte(resp.CertificatePEM), keyPEM, []byte(resp.CAPEM)); err != nil {
		a.log.Error("could not apply the renewed certificate", "error", err.Error())
		return
	}
	a.cfgMu.Lock()
	a.cfg.CertExpiresAt = &resp.CertificateExpiry
	cfg := a.cfg
	a.cfgMu.Unlock()
	if err := config.Save(a.dataDir, cfg); err != nil {
		a.log.Warn("could not persist the certificate date", "error", err.Error())
	}
	a.log.Info("certificado mTLS renovado", "expira", resp.CertificateExpiry.Format(time.RFC3339))
}

func (a *Agent) hostname() string {
	a.cfgMu.Lock()
	h := a.cfg.Hostname
	a.cfgMu.Unlock()
	if h != "" {
		return h
	}
	if osHost, err := os.Hostname(); err == nil && osHost != "" {
		return osHost
	}
	return "bdr-agent"
}

// --- Inventario ---

func (a *Agent) sendInventory(ctx context.Context) {
	invCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	inv, err := inventory.Collect(invCtx)
	if err != nil {
		a.log.Warn("inventario no recogido", "error", err.Error())
		return
	}
	if err := a.httpClient().PutInventory(invCtx, inv); err != nil {
		a.log.Warn("inventario no enviado", "error", err.Error())
		return
	}
	a.log.Debug("inventario enviado", "hostname", inv.Hostname)
}

// --- Jobs ---

func (a *Agent) runOneJob(ctx context.Context) {
	wait := a.leaseWait
	if wait < 0 {
		wait = 0
	}
	leaseCtx, cancel := context.WithTimeout(ctx, time.Duration(wait+10)*time.Second)
	defer cancel()
	job, err := a.httpClient().LeaseJob(leaseCtx, wait)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("could not request a job", "error", err.Error())
		}
		return
	}
	if job == nil {
		return
	}
	a.executeJob(ctx, job)
}

func (a *Agent) executeJob(ctx context.Context, job *contracts.JobView) {
	state := contracts.StateRunning
	if job.Type == contracts.JobTypeRestoreFile {
		state = contracts.StateRestoring
	}

	jobCtx, jobCancel := context.WithCancel(ctx)
	defer jobCancel()
	a.setActive(job.ID, state, jobCancel)
	defer a.clearActive(job.ID)

	a.log.Info("job recibido", "job_id", job.ID, "type", job.Type)

	// Los jobs de migración directa no usan el storage de backup (S3/Kopia).
	var creds *contracts.RepositoryCredentials
	if !isDirectMigrationJob(job.Type) {
		targetID := storageTargetFromJob(*job)
		var err error
		if targetID != "" {
			a.log.Info("using target repository", "target", targetID)
			creds, err = a.httpClient().RepositoryCredentialsFor(ctx, targetID)
		} else {
			creds, err = a.httpClient().RepositoryCredentials(ctx)
		}
		if err != nil {
			a.completeWithError(ctx, job.ID, jobs.ErrorCode(err), "could not obtain repository credentials: "+err.Error())
			return
		}
		if creds == nil {
			a.log.Info("repository not configured on the server; local Kopia configuration will be used")
		}
		if creds != nil {
			a.log.Debug("credenciales de repositorio recibidas", "kind", creds.Kind, "version", creds.Version)
		}
	}

	// Jobs del proveedor VMware: las credenciales de la instancia NO viajan
	// en el payload (se persisten en el estado del servidor). El agente las
	// solicita vinculadas a ESTE job y al rol correspondiente.
	var vmwareCreds, vmwareTarget *contracts.VMwareCredentials
	cli := a.httpClient()
	if contracts.IsVMwareJob(job.Type) {
		vc, verr := cli.VMwareCredentials(ctx, job.ID, contracts.VMwareRoleSource)
		if verr != nil {
			a.completeWithError(ctx, job.ID, "E_VMWARE_CREDENTIALS",
				"could not obtain VMware credentials: "+verr.Error())
			return
		}
		vmwareCreds = vc
		a.log.Debug("credenciales VMware recibidas", "instance", vc.InstanceID, "expires_at", vc.ExpiresAt.Format(time.RFC3339))
		// El restore cross-vCenter necesita además el destino (fase 10);
		// el payload puede indicarlo con target_instance_id + role target.
		if job.Type == contracts.JobTypeVMwareRestore {
			var rp struct {
				TargetInstanceID string `json:"target_instance_id"`
			}
			if json.Unmarshal(job.Payload, &rp) == nil && rp.TargetInstanceID != "" &&
				rp.TargetInstanceID != vc.InstanceID {
				vt, terr := cli.VMwareCredentials(ctx, job.ID, contracts.VMwareRoleTarget)
				if terr != nil {
					a.completeWithError(ctx, job.ID, "E_VMWARE_CREDENTIALS",
						"could not obtain VMware credentials for the restore target: "+terr.Error())
					return
				}
				vmwareTarget = vt
			}
		}
	} else if job.Type == contracts.JobTypeMigratePVEToVMware || job.Type == contracts.JobTypeMigratePhysicalToVMware {
		vt, terr := cli.VMwareCredentials(ctx, job.ID, contracts.VMwareRoleTarget)
		if terr != nil {
			a.completeWithError(ctx, job.ID, "E_VMWARE_CREDENTIALS",
				"could not obtain VMware credentials for the migration target: "+terr.Error())
			return
		}
		vmwareTarget = vt
	} else if job.Type == contracts.JobTypeMigrateVMwareToPVESend {
		vc, verr := cli.VMwareCredentials(ctx, job.ID, contracts.VMwareRoleSource)
		if verr != nil {
			a.completeWithError(ctx, job.ID, "E_VMWARE_CREDENTIALS",
				"could not obtain VMware credentials for the migration source: "+verr.Error())
			return
		}
		vmwareCreds = vc
	}

	batcher := newLogBatcher(cli, job.ID, a.log)
	defer batcher.Close()

	opts := jobs.RunOptions{
		Credentials:   creds,
		VMware:        vmwareCreds,
		VMwareTarget:  vmwareTarget,
		MigrateStream: cli,
		Progress: func(p jobs.Progress) {
			pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			resp, perr := cli.JobProgress(pctx, job.ID, contracts.JobProgressRequest{
				Progress:   p.Percent,
				Message:    p.Message,
				BytesDone:  p.BytesDone,
				BytesTotal: p.BytesTotal,
			})
			if perr != nil {
				a.log.Debug("progreso no enviado", "job_id", job.ID, "error", perr.Error())
				return
			}
			if resp.CancelRequested {
				a.log.Info("cancellation requested by the server", "job_id", job.ID)
				a.requestCancel(job.ID)
			}
		},
		Log: func(level, message string) {
			batcher.Add(level, message)
		},
	}

	batcher.Add("info", "job iniciado ("+job.Type+")")
	result, execErr := a.executor.Execute(jobCtx, *job, opts)
	if execErr != nil {
		if jobCtx.Err() != nil || jobs.ErrorCode(execErr) == "E_CANCELED" {
			batcher.Add("warn", "job cancelado")
			a.complete(ctx, job.ID, contracts.JobCompleteRequest{
				State:        contracts.JobCanceled,
				ErrorCode:    "E_CANCELED",
				ErrorMessage: "cancelled at the administrator's request",
				Result:       jobs.FailureResult(execErr),
			})
			a.log.Info("job cancelado", "job_id", job.ID)
			return
		}
		code := jobs.ErrorCode(execErr)
		batcher.Add("error", "job fallido: "+execErr.Error())
		a.complete(ctx, job.ID, contracts.JobCompleteRequest{
			State:        contracts.JobFailed,
			ErrorCode:    code,
			ErrorMessage: execErr.Error(),
			Result:       jobs.FailureResult(execErr),
		})
		a.log.Error("job fallido", "job_id", job.ID, "code", code, "error", execErr.Error())
		return
	}

	batcher.Add("info", "job completado correctamente")
	if err := a.complete(ctx, job.ID, contracts.JobCompleteRequest{
		State: contracts.JobSucceeded, Result: result,
	}); err != nil {
		a.log.Warn("could not close the job", "job_id", job.ID, "error", err.Error())
		return
	}
	a.log.Info("job completado", "job_id", job.ID)
}

func (a *Agent) completeWithError(ctx context.Context, jobID, code, message string) {
	if err := a.complete(ctx, jobID, contracts.JobCompleteRequest{
		State: contracts.JobFailed, ErrorCode: code, ErrorMessage: message,
	}); err != nil {
		a.log.Warn("could not report the job failure", "job_id", jobID, "error", err.Error())
	}
}

func (a *Agent) complete(ctx context.Context, jobID string, req contracts.JobCompleteRequest) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.httpClient().CompleteJob(cctx, jobID, req)
}

// --- Estado compartido con el heartbeat ---

func (a *Agent) setActive(jobID, state string, cancel context.CancelFunc) {
	a.mu.Lock()
	a.activeID, a.activeState, a.cancel = jobID, state, cancel
	a.mu.Unlock()
}

func (a *Agent) clearActive(jobID string) {
	a.mu.Lock()
	if a.activeID == jobID {
		a.activeID, a.activeState, a.cancel = "", "", nil
	}
	a.mu.Unlock()
}

// capabilities anuncia los motores que este binario soporta. La negociación
// permite al servidor negarse a asignar jobs a agentes sin el motor pedido.
func (a *Agent) capabilities() []string {
	caps := []string{
		contracts.CapabilityVMware,
		// Fase 8: backup incremental por CBT (QueryChangedDiskAreas).
		contracts.CapabilityVMwareCBT,
		contracts.CapabilityMigrateVMwarePVE,
		contracts.CapabilityMigratePhysicalPVE,
		contracts.CapabilityMigratePhysicalVMware,
	}
	if runtime.GOOS == "linux" {
		caps = append(caps,
			contracts.CapabilityMigratePVEVMware,
			contracts.CapabilityMigratePVEPVE,
			contracts.CapabilityMigrateLocal,
			contracts.CapabilityPVEHostConfig,
			contracts.CapabilityMigrateLXCPVE,
		)
	}
	return caps
}

func isDirectMigrationJob(jobType string) bool {
	return jobType == contracts.JobTypeMigratePVEToVMware ||
		jobType == contracts.JobTypeMigratePVESend ||
		jobType == contracts.JobTypeMigratePVERecv ||
		jobType == contracts.JobTypeMigrateVMwareToPVESend ||
		jobType == contracts.JobTypeMigratePhysicalToPVESend ||
		jobType == contracts.JobTypeMigratePhysicalToVMware ||
		jobType == contracts.JobTypeMigrateLXCSend ||
		jobType == contracts.JobTypeMigrateLXCRecv ||
		jobType == contracts.JobTypeMigratePVEHostSend ||
		jobType == contracts.JobTypeMigratePVEHostRecv
}

// storageTargetFromJob extrae el destino de almacenamiento del payload
// (BackupJobPayload / ImageJobPayload); vacío si no aplica.
func storageTargetFromJob(job contracts.JobView) string {
	var p struct {
		StorageTargetID string `json:"storage_target_id"`
	}
	if json.Unmarshal(job.Payload, &p) != nil {
		return ""
	}
	return p.StorageTargetID
}

func (a *Agent) current() (state, jobID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeID == "" {
		return contracts.StateIdle, ""
	}
	return a.activeState, a.activeID
}

func (a *Agent) requestCancel(jobID string) {
	a.mu.Lock()
	id := a.activeID
	cancel := a.cancel
	a.mu.Unlock()
	if id == jobID && cancel != nil {
		cancel()
	}
}
