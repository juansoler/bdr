package cli

import (
	"context"
	"flag"
	"fmt"
	"sort"

	"github.com/juansoler/bdr/packages/version"
)

func (a *App) cmdVersion(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl version", a.Err)
	var clientOnly bool
	fs.BoolVar(&clientOnly, "client", false, "muestra solo la versión de bdrctl")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}

	out := map[string]any{"client": version.Version}
	if !clientOnly {
		if cli, _, err := a.Client(false); err == nil {
			if h, err := cli.Health(ctx); err == nil {
				out["server"] = h.Version
				out["server_status"] = h.Status
			}
		}
	}

	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, out)
	}
	fmt.Fprintf(a.Out, "bdrctl: %s\n", version.Version)
	if sv, ok := out["server"].(string); ok && sv != "" {
		fmt.Fprintf(a.Out, "bdr-control: %s (%s)\n", sv, out["server_status"])
	}
	return nil
}

func (a *App) cmdStatus(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl status", a.Err)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}

	cli, rc, err := a.Client(true)
	if err != nil {
		return err
	}
	health, err := cli.SystemHealth(ctx)
	if err != nil {
		return err
	}
	summary, err := cli.Summary(ctx)
	if err != nil {
		return err
	}

	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, map[string]any{
			"server":  rc.URL,
			"profile": rc.ProfileName,
			"health":  health,
			"summary": summary,
		})
	}

	fmt.Fprintf(a.Out, "Servidor: %s (perfil=%s · v%s · estado=%s)\n\n",
		rc.URL, rc.ProfileName, health.Version, health.Status)

	compKeys := make([]string, 0, len(health.Components))
	for k := range health.Components {
		compKeys = append(compKeys, k)
	}
	sort.Strings(compKeys)
	var rows [][]string
	for _, k := range compKeys {
		rows = append(rows, []string{k, health.Components[k]})
	}
	offline := summary.AgentsTotal - summary.AgentsOnline - summary.AgentsRevoked
	if offline < 0 {
		offline = 0
	}
	alertsOpen := 0
	for _, n := range summary.AlertsOpen {
		alertsOpen += n
	}
	rows = append(rows,
		[]string{"equipos", fmt.Sprintf("%d total (%d online, %d offline, %d revocados)", summary.AgentsTotal, summary.AgentsOnline, offline, summary.AgentsRevoked)},
		[]string{"jobs activos", fmt.Sprintf("%d", summary.JobsActive)},
		[]string{"alertas abiertas", fmt.Sprintf("%d", alertsOpen)},
		[]string{"restore points", fmt.Sprintf("%d (%s)", summary.RestorePoints, humanBytes(summary.LogicalBytes))},
	)
	writeTable(a.Out, []string{"COMPONENTE / MÉTRICA", "ESTADO"}, rows)
	return nil
}
