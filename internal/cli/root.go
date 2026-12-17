package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/version"
)

// GlobalOpts contiene los flags globales aplicables a cualquier comando.
type GlobalOpts struct {
	URL            string
	Token          string
	Profile        string
	ConfigPath     string
	CAFile         string
	Insecure       bool
	InsecureSet    bool
	Output         string
	Quiet          bool
	Timeout        time.Duration
	IdempotencyKey string
	NoColor        bool
	ShowVersion    bool
	ShowHelp       bool
}

// App encapsula los streams E/S y las opciones globales de una invocación.
type App struct {
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
	Opts   GlobalOpts
	Format OutputFormat
	Config *FileConfig
}

// Run es el punto de entrada principal de bdrctl.
func Run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	opts, rest, err := parseGlobalArgs(args)
	if err != nil {
		return err
	}
	if opts.ShowVersion {
		fmt.Fprintf(out, "bdrctl %s\n", version.Version)
		return nil
	}
	format, err := parseOutputFormat(opts.Output)
	if err != nil {
		return err
	}
	cfg, err := LoadConfig(opts.ConfigPath)
	if err != nil {
		return err
	}
	app := &App{
		In:     in,
		Out:    out,
		Err:    errOut,
		Opts:   opts,
		Format: format,
		Config: cfg,
	}

	if len(rest) == 0 || (opts.ShowHelp && len(rest) == 0) {
		app.printRootHelp()
		return nil
	}

	cmd := rest[0]
	sub := rest[1:]
	if opts.ShowHelp && cmd != "help" {
		// Propagar --help al subcomando
		sub = append([]string{"--help"}, sub...)
	}

	switch cmd {
	case "help":
		app.printRootHelp()
		return nil
	case "version":
		return app.cmdVersion(ctx, sub)
	case "login":
		return app.cmdLogin(ctx, sub)
	case "logout":
		return app.cmdLogout(ctx, sub)
	case "whoami":
		return app.cmdWhoami(ctx, sub)
	case "context", "ctx":
		return app.cmdContext(ctx, sub)
	case "status":
		return app.cmdStatus(ctx, sub)
	case "agents", "agent":
		return app.cmdAgents(ctx, sub)
	case "groups", "group":
		return app.cmdGroups(ctx, sub)
	case "plans", "plan":
		return app.cmdPlans(ctx, sub)
	case "jobs", "job":
		return app.cmdJobs(ctx, sub)
	case "restore-points", "restore-point", "rp":
		return app.cmdRestorePoints(ctx, sub)
	case "alerts", "alert":
		return app.cmdAlerts(ctx, sub)
	case "storage":
		return app.cmdStorage(ctx, sub)
	case "tokens", "token":
		return app.cmdTokens(ctx, sub)
	case "audit":
		return app.cmdAudit(ctx, sub)
	case "config":
		return app.cmdConfig(ctx, sub)
	case "shell", "ssh":
		return app.cmdShell(ctx, sub)
	case "terminal":
		return app.cmdTerminal(ctx, sub)
	case "api":
		return app.cmdAPI(ctx, sub)
	case "completion":
		return app.cmdCompletion(ctx, sub)
	default:
		return usageErrorf("comando desconocido %q (ejecuta `bdrctl --help`)", cmd)
	}
}

// Client construye un bdrclient.Client listo para usar con la configuración efectiva.
func (a *App) Client(requireToken bool) (*bdrclient.Client, ResolvedConn, error) {
	rc := resolveConnection(a.Opts, a.Config)
	if rc.URL == "" {
		return nil, rc, authErrorf("no hay URL de servidor configurada (usa `bdrctl login --url ...` o BDR_URL)")
	}
	if requireToken && rc.Token == "" {
		return nil, rc, authErrorf("no hay token configurado para el perfil %q (usa `bdrctl login` o BDR_TOKEN)", rc.ProfileName)
	}
	timeout := a.Opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cli, err := bdrclient.New(bdrclient.Config{
		BaseURL:            rc.URL,
		Token:              rc.Token,
		Timeout:            timeout,
		CAFile:             rc.CAFile,
		InsecureSkipVerify: rc.Insecure,
		IdempotencyKey:     a.Opts.IdempotencyKey,
	})
	if err != nil {
		return nil, rc, err
	}
	return cli, rc, nil
}

// parseGlobalArgs extrae flags globales en cualquier posición de la línea de
// comandos (antes o después del subcomando) manteniendo el orden del resto.
func parseGlobalArgs(args []string) (GlobalOpts, []string, error) {
	opts := GlobalOpts{
		Output:  "table",
		Timeout: 30 * time.Second,
	}
	var rest []string
	afterDoubleDash := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if afterDoubleDash {
			rest = append(rest, arg)
			continue
		}
		if arg == "--" {
			afterDoubleDash = true
			rest = append(rest, arg)
			continue
		}
		if arg == "-h" || arg == "--help" {
			opts.ShowHelp = true
			continue
		}
		if arg == "--version" {
			opts.ShowVersion = true
			continue
		}
		if arg == "-q" || arg == "--quiet" {
			opts.Quiet = true
			continue
		}
		if arg == "--no-color" {
			opts.NoColor = true
			continue
		}
		if arg == "--insecure" {
			opts.Insecure = true
			opts.InsecureSet = true
			continue
		}

		// Flags con valor (= o siguiente argumento).
		if name, val, ok := splitGlobalFlag(arg); ok {
			if val == "" {
				if i+1 >= len(args) {
					return opts, nil, usageErrorf("falta el valor para %s", name)
				}
				i++
				val = args[i]
			}
			switch name {
			case "--url":
				opts.URL = val
			case "--token":
				opts.Token = val
			case "--profile":
				opts.Profile = val
			case "--config":
				opts.ConfigPath = val
			case "--ca-file":
				opts.CAFile = val
			case "-o", "--output":
				opts.Output = val
			case "--timeout":
				d, err := time.ParseDuration(val)
				if err != nil {
					return opts, nil, usageErrorf("timeout inválido %q: %v", val, err)
				}
				opts.Timeout = d
			case "--idempotency-key":
				opts.IdempotencyKey = val
			}
			continue
		}

		rest = append(rest, arg)
	}
	return opts, rest, nil
}

func splitGlobalFlag(arg string) (name, val string, matched bool) {
	globals := []string{
		"--url", "--token", "--profile", "--config", "--ca-file",
		"-o", "--output", "--timeout", "--idempotency-key",
	}
	for _, g := range globals {
		if arg == g {
			return g, "", true
		}
		if strings.HasPrefix(arg, g+"=") {
			return g, strings.TrimPrefix(arg, g+"="), true
		}
	}
	return "", "", false
}

func (a *App) printRootHelp() {
	fmt.Fprint(a.Out, `bdrctl — CLI de operación del plano de control de BDR

Uso:
  bdrctl [flags globales] <comando> [subcomando] [flags]

Autenticación y contexto:
  login              Autentica contra bdr-control (por token o email/password/TOTP)
  logout             Elimina la credencial local (--revoke para revocar en servidor)
  whoami             Muestra identidad, rol y permisos actuales
  context            Gestiona perfiles de conexión (list, use, current, delete)

Operación:
  status             Resumen global del entorno (salud, equipos, jobs, alertas)
  agents             Equipos protegidos (list, get, backup, maintenance, upgrade, revoke, delete, installer, ...)
  groups             Grupos de equipos y ventanas de mantenimiento
  plans              Planes de backup y asignaciones
  jobs               Cola de trabajos (list, get, events, watch, cancel, retry)
  restore-points     Puntos de recuperación (alias: rp)
  alerts             Alertas operativas (list, ack, resolve)
  storage            Destinos NAS/S3 y repositorios Kopia

Administración y acceso remoto:
  shell <equipo>     Abre una terminal remota interactiva (PTY sobre WebSocket)
  terminal           Gestiona sesiones de terminal activas (sessions, close)
  tokens             Lista, crea o revoca tokens de API (--mine para personales)
  audit              Consulta, verifica SHA-256 y exporta auditoría
  config             Exporta o restaura snapshot de configuración
  api <METHOD> <PATH> Invoca cualquier endpoint /api/v1/... directamente
  completion         Genera autocompletado para bash, zsh, fish o powershell
  version            Muestra versión de cliente y servidor

Flags globales:
  --url URL              URL del servidor bdr-control (env: BDR_URL)
  --token TOKEN          Bearer token bdt_... (env: BDR_TOKEN)
  --profile NOMBRE       Perfil a usar (env: BDR_PROFILE)
  --config RUTA          Fichero de configuración alternativo (env: BDR_CONFIG)
  --ca-file RUTA         Certificado CA PEM personalizado (env: BDR_CA_FILE)
  --insecure             Omite verificación TLS (env: BDR_INSECURE=1)
  -o, --output FORMATO   table | wide | json | yaml (default: table)
  -q, --quiet            Imprime solo IDs (ideal para scripts)
  --timeout DURACIÓN     Timeout HTTP (default: 30s)
  --idempotency-key KEY  Cabecera Idempotency-Key para POST
  --version              Muestra versión de bdrctl y sale
`)
}
