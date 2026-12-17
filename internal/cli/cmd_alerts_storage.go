package cli

import (
	"context"
	"flag"
	"fmt"
)

func (a *App) cmdAlerts(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl alerts <subcomando>

Subcomandos:
  list [--state open|acknowledged|resolved]
  ack <alert-id>
  resolve <alert-id>
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		fs := newFlagSet("bdrctl alerts list", a.Err)
		var state string
		fs.StringVar(&state, "state", "", "filtrar por estado")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		list, err := cli.ListAlerts(ctx, state)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, al := range list.Items {
				ids = append(ids, al.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, al := range list.Items {
			rows = append(rows, []string{
				shortID(al.ID), al.Severity, al.State, al.Kind, al.Title, relTime(&al.LastAt),
			})
		}
		writeTable(a.Out, []string{"ID", "SEV.", "ESTADO", "TIPO", "TÍTULO", "ÚLTIMA"}, rows)
		return nil

	case "ack":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl alerts ack <alert-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		if err := cli.AckAlert(ctx, args[1]); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Alerta %s reconocida\n", args[1])
		return nil

	case "resolve":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl alerts resolve <alert-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		if err := cli.ResolveAlert(ctx, args[1]); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Alerta %s resuelta\n", args[1])
		return nil

	default:
		return usageErrorf("subcomando alerts desconocido: %s", args[0])
	}
}

func (a *App) cmdStorage(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl storage <subcomando>

Subcomandos:
  list              Lista destinos de almacenamiento (S3/SMB/NAS)
  test <target-id>  Verifica conectividad del destino
  sync <target-id>  Lanza sincronización del repositorio Kopia
  delete <id>       Elimina un destino (--yes)
  repos             Lista repositorios configurados
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		list, err := cli.ListStorageTargets(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, t := range list.Items {
				ids = append(ids, t.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, t := range list.Items {
			loc := t.Path
			if t.Bucket != "" {
				loc = t.Endpoint + "/" + t.Bucket
			}
			rows = append(rows, []string{
				shortID(t.ID), t.Name, t.Kind, loc, fmt.Sprintf("%v", t.Enabled), t.LastSyncStatus,
			})
		}
		writeTable(a.Out, []string{"ID", "NOMBRE", "TIPO", "DESTINO", "ACTIVO", "ÚLT. SYNC"}, rows)
		return nil

	case "test":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl storage test <target-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		res, err := cli.VerifyStorageTarget(ctx, args[1])
		if err != nil {
			return err
		}
		return writeStructured(a.Out, OutputJSON, res)

	case "sync":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl storage sync <target-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		if err := cli.SyncStorageTarget(ctx, args[1]); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Sincronización iniciada para destino %s\n", args[1])
		return nil

	case "delete", "rm":
		fs := newFlagSet("bdrctl storage delete", a.Err)
		var yes bool
		fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl storage delete <target-id> [--yes]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Eliminar el destino %s?", fs.Arg(0)), yes)
		if err != nil || !ok {
			return err
		}
		if err := cli.DeleteStorageTarget(ctx, fs.Arg(0)); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Destino %s eliminado\n", fs.Arg(0))
		return nil

	case "repos":
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		list, err := cli.ListRepositories(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		var rows [][]string
		for _, r := range list.Items {
			loc := r.Path
			if r.URL != "" {
				loc = r.URL
			}
			rows = append(rows, []string{shortID(r.ID), r.Name, r.Kind, loc, r.Status})
		}
		writeTable(a.Out, []string{"ID", "NOMBRE", "TIPO", "UBICACIÓN", "ESTADO"}, rows)
		return nil

	default:
		return usageErrorf("subcomando storage desconocido: %s", args[0])
	}
}
