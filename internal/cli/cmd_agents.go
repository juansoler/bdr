package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"

	"github.com/juansoler/bdr/packages/contracts"
)

func (a *App) cmdAgents(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl agents <subcomando>

Subcomandos:
  list                       Lista todos los equipos
  get <equipo>               Detalle del equipo (planes, jobs y restore points recientes)
  backup <equipo>            Lanza un backup bajo demanda (--plan, --watch)
  maintenance <equipo>       Activa o limpia modo mantenimiento (--minutes N, --reason ...)
  upgrade <equipo>           Solicita actualización del agente
  revoke <equipo>            Revoca certificado y acceso del agente
  delete <equipo>            Elimina un agente revocado
  reconnect-token <equipo>   Genera token para reconectar conservando identidad
  installer                  Genera instalador preconfigurado (--os, --arch)
  plans <equipo>             Lista planes efectivos del equipo
  inventory <equipo>         Histórico de inventario hardware/software
`)
		return nil
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list", "ls":
		return a.agentsList(ctx, rest)
	case "get":
		return a.agentsGet(ctx, rest)
	case "backup":
		return a.agentsBackup(ctx, rest)
	case "maintenance":
		return a.agentsMaintenance(ctx, rest)
	case "upgrade":
		return a.agentsUpgrade(ctx, rest)
	case "revoke":
		return a.agentsRevoke(ctx, rest)
	case "delete", "rm":
		return a.agentsDelete(ctx, rest)
	case "reconnect-token":
		return a.agentsReconnectToken(ctx, rest)
	case "installer":
		return a.agentsInstaller(ctx, rest)
	case "plans":
		return a.agentsPlans(ctx, rest)
	case "inventory":
		return a.agentsInventory(ctx, rest)
	default:
		return usageErrorf("subcomando agents desconocido: %s", sub)
	}
}

func (a *App) agentsList(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents list", a.Err)
	var onlineOnly, offlineOnly bool
	fs.BoolVar(&onlineOnly, "online", false, "solo equipos en línea")
	fs.BoolVar(&offlineOnly, "offline", false, "solo equipos sin conexión")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	list, err := cli.ListAgents(ctx)
	if err != nil {
		return err
	}
	items := make([]contracts.AgentView, 0, len(list.Items))
	for _, ag := range list.Items {
		if onlineOnly && ag.Status != "online" {
			continue
		}
		if offlineOnly && ag.Status == "online" {
			continue
		}
		items = append(items, ag)
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, contracts.AgentList{Items: items})
	}
	if a.Opts.Quiet {
		ids := make([]string, 0, len(items))
		for _, ag := range items {
			ids = append(ids, ag.ID)
		}
		writeIDs(a.Out, ids)
		return nil
	}
	var rows [][]string
	for _, ag := range items {
		state := ag.Status
		if state == "" {
			state = "offline"
		}
		if ag.RevokedAt != nil {
			state = "revoked"
		}
		if a.Format == OutputWide {
			rows = append(rows, []string{
				ag.ID, ag.Hostname, ag.OSFamily + "/" + ag.Arch, ag.AgentVersion,
				state, relTime(ag.LastSeenAt), fmt.Sprintf("%d", len(ag.Groups)),
			})
		} else {
			rows = append(rows, []string{
				shortID(ag.ID), ag.Hostname, ag.OSFamily + "/" + ag.Arch, ag.AgentVersion,
				state, relTime(ag.LastSeenAt),
			})
		}
	}
	if a.Format == OutputWide {
		writeTable(a.Out, []string{"ID", "HOSTNAME", "PLATAFORMA", "VERSIÓN", "ESTADO", "ÚLTIMO CONTACTO", "GRUPOS"}, rows)
	} else {
		writeTable(a.Out, []string{"ID", "HOSTNAME", "PLATAFORMA", "VERSIÓN", "ESTADO", "ÚLTIMO CONTACTO"}, rows)
	}
	return nil
}

func (a *App) agentsGet(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents get", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents get <equipo>")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	detail, err := cli.GetAgent(ctx, id)
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, detail)
	}
	if a.Opts.Quiet {
		fmt.Fprintln(a.Out, detail.Agent.ID)
		return nil
	}
	ag := detail.Agent
	writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
		{"ID", ag.ID},
		{"Hostname", ag.Hostname},
		{"Plataforma", ag.OSFamily + " " + ag.OSVersion + " (" + ag.Arch + ")"},
		{"Versión agente", ag.AgentVersion},
		{"Estado", ag.Status},
		{"Estado reportado", ag.ReportedState},
		{"Último contacto", relTime(ag.LastSeenAt)},
		{"Planes efectivos", fmt.Sprintf("%d", len(detail.EffectivePlans))},
		{"Jobs recientes", fmt.Sprintf("%d", len(detail.RecentJobs))},
		{"Restore points", fmt.Sprintf("%d", len(detail.RestorePoints))},
	})
	return nil
}

func (a *App) agentsBackup(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents backup", a.Err)
	var (
		planRef string
		watch   bool
	)
	fs.StringVar(&planRef, "plan", "", "ID o nombre del plan a ejecutar")
	fs.BoolVar(&watch, "watch", false, "esperar y mostrar progreso en vivo (SSE)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents backup <equipo> [--plan PLAN] [--watch]")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	agentID, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	req := contracts.BackupRequest{}
	if planRef != "" {
		pid, err := resolvePlanID(ctx, cli, planRef)
		if err != nil {
			return err
		}
		req.PlanID = pid
	}
	resp, err := cli.TriggerAgentBackup(ctx, agentID, req)
	if err != nil {
		return err
	}
	if watch {
		return a.watchJob(ctx, cli, resp.JobID)
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, resp)
	}
	if a.Opts.Quiet {
		fmt.Fprintln(a.Out, resp.JobID)
		return nil
	}
	fmt.Fprintf(a.Out, "Backup encolado: job=%s state=%s\n", resp.JobID, resp.State)
	return nil
}

func (a *App) agentsMaintenance(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents maintenance", a.Err)
	var minutes int
	var reason string
	fs.IntVar(&minutes, "minutes", 60, "duración en minutos (0 para desactivar)")
	fs.StringVar(&reason, "reason", "", "motivo")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents maintenance <equipo> --minutes N")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	ag, err := cli.SetAgentMaintenance(ctx, id, contracts.MaintenanceRequest{
		DurationMinutes: minutes,
		Reason:          reason,
	})
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, ag)
	}
	fmt.Fprintf(a.Out, "Mantenimiento actualizado para %s (in_maintenance=%v)\n", ag.Hostname, ag.InMaintenance)
	return nil
}

func (a *App) agentsUpgrade(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents upgrade", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents upgrade <equipo>")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	if err := cli.UpgradeAgent(ctx, id); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Actualización solicitada para el agente %s\n", id)
	return nil
}

func (a *App) agentsRevoke(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents revoke", a.Err)
	var reason string
	var yes bool
	fs.StringVar(&reason, "reason", "revocado desde bdrctl", "motivo de revocación")
	fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents revoke <equipo> [--yes]")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Revocar certificado y acceso del agente %s?", id), yes)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := cli.RevokeAgent(ctx, id, reason); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Agente %s revocado\n", id)
	return nil
}

func (a *App) agentsDelete(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents delete", a.Err)
	var yes bool
	fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents delete <equipo> [--yes]")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Eliminar el agente %s?", id), yes)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := cli.DeleteAgent(ctx, id); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Agente %s eliminado\n", id)
	return nil
}

func (a *App) agentsReconnectToken(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents reconnect-token", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents reconnect-token <equipo>")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	res, err := cli.ReconnectToken(ctx, id)
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, res)
	}
	if a.Opts.Quiet {
		fmt.Fprintln(a.Out, res.Token)
		return nil
	}
	fmt.Fprintf(a.Out, "Token: %s\nExpira: %s\n", res.Token, fmtTime(res.ExpiresAt))
	if res.OneLiner != "" {
		fmt.Fprintf(a.Out, "Comando:\n  %s\n", res.OneLiner)
	}
	return nil
}

func (a *App) agentsInstaller(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents installer", a.Err)
	var osName, arch, host, note string
	var ttl int
	fs.StringVar(&osName, "os", "linux", "sistema operativo (linux|darwin|windows)")
	fs.StringVar(&arch, "arch", "amd64", "arquitectura (amd64|arm64|arm)")
	fs.StringVar(&host, "hostname", "", "hostname esperado (opcional)")
	fs.StringVar(&note, "note", "", "nota (opcional)")
	fs.IntVar(&ttl, "ttl", 3600, "validez en segundos")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	res, err := cli.CreateInstaller(ctx, contracts.InstallerRequest{
		OS:               osName,
		Arch:             arch,
		ExpiresInSeconds: ttl,
		ExpectedHostname: host,
		Note:             note,
	})
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, res)
	}
	if a.Opts.Quiet {
		fmt.Fprintln(a.Out, res.OneLiner)
		return nil
	}
	fmt.Fprintf(a.Out, "Token: %s\nExpira: %s\nOne-liner:\n  %s\n", res.Token, fmtTime(res.ExpiresAt), res.OneLiner)
	return nil
}

func (a *App) agentsPlans(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents plans", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents plans <equipo>")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	list, err := cli.AgentEffectivePlans(ctx, id)
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, list)
	}
	var rows [][]string
	for _, p := range list.Items {
		via := p.Via
		if p.Via == "group" && p.GroupName != "" {
			via = "group:" + p.GroupName
		}
		rows = append(rows, []string{shortID(p.Plan.ID), p.Plan.Name, p.Plan.Kind, p.Plan.Schedule, via})
	}
	writeTable(a.Out, []string{"PLAN ID", "NOMBRE", "TIPO", "CRON", "ORIGEN"}, rows)
	return nil
}

func (a *App) agentsInventory(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl agents inventory", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl agents inventory <equipo>")
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	id, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}
	hist, err := cli.AgentInventory(ctx, id)
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, hist)
	}
	var rows [][]string
	for _, rec := range hist.Items {
		var inv contracts.Inventory
		_ = json.Unmarshal(rec.Inventory, &inv)
		rows = append(rows, []string{
			fmtTime(rec.CollectedAt), inv.OSFamily, inv.Arch,
			fmt.Sprintf("%d", inv.CPUCores), humanBytes(inv.RAMMB * 1024 * 1024),
			fmt.Sprintf("%d", len(inv.Disks)),
		})
	}
	writeTable(a.Out, []string{"FECHA", "SO", "ARCH", "CPUS", "RAM", "DISCOS"}, rows)
	return nil
}
