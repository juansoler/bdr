package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
)

func (a *App) cmdRestorePoints(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl restore-points <subcomando>   (alias: rp)

Subcomandos:
  list                                 Lista puntos de recuperación (--agent, --kind, --limit)
  get <rp-id>                          Detalle de un punto de recuperación
  files <rp-id> [--path /]             Navega archivos dentro del snapshot
  search <rp-id> <query> [--path /]    Busca archivos por nombre
  verify <rp-id> [--files-percent N] [--watch]  Verifica integridad del punto de recuperación
  restore-files <rp-id> --agent A --dest DIR [--item RUTA] [--overwrite] [--in-place]
  delete <rp-id> [--yes]               Elimina un punto de recuperación (admin)
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		fs := newFlagSet("bdrctl rp list", a.Err)
		var agentRef, kind string
		var limit int
		fs.StringVar(&agentRef, "agent", "", "filtrar por equipo")
		fs.StringVar(&kind, "kind", "", "filtrar por tipo (file|image|sql|pg|vmware|proxmox)")
		fs.IntVar(&limit, "limit", 50, "máximo de resultados")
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
		f := bdrclient.RestorePointFilter{Kind: kind, Limit: limit}
		if agentRef != "" {
			aid, err := resolveAgentID(ctx, cli, agentRef)
			if err != nil {
				return err
			}
			f.AgentID = aid
		}
		list, err := cli.ListRestorePoints(ctx, f)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, rp := range list.Items {
				ids = append(ids, rp.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, rp := range list.Items {
			rows = append(rows, []string{
				shortID(rp.ID), rp.Hostname, rp.Kind, rp.SourcePath,
				humanBytes(rp.SizeBytes), rp.VerifyState, fmtTime(rp.CreatedAt),
			})
		}
		writeTable(a.Out, []string{"ID", "EQUIPO", "TIPO", "ORIGEN", "TAMAÑO", "VERIF.", "FECHA"}, rows)
		return nil

	case "get":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl rp get <rp-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		rp, err := cli.GetRestorePoint(ctx, args[1])
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, rp)
		}
		writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
			{"ID", rp.ID},
			{"Equipo", rp.Hostname + " (" + rp.AgentID + ")"},
			{"Tipo", rp.Kind},
			{"Origen", rp.SourcePath},
			{"Tamaño", humanBytes(rp.SizeBytes)},
			{"Archivos / Dirs", fmt.Sprintf("%d / %d", rp.Files, rp.Dirs)},
			{"Verificación", rp.VerifyState},
			{"Creado", fmtTime(rp.CreatedAt)},
		})
		return nil

	case "files":
		fs := newFlagSet("bdrctl rp files", a.Err)
		var path string
		fs.StringVar(&path, "path", "", "ruta relativa dentro del snapshot")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl rp files <rp-id> [--path RUTA]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		res, err := cli.ListRestorePointFiles(ctx, fs.Arg(0), path)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, res)
		}
		var rows [][]string
		for _, e := range res.Entries {
			rows = append(rows, []string{e.Type, humanBytes(e.Size), fmtTime(e.MTime), e.Path})
		}
		writeTable(a.Out, []string{"TIPO", "TAMAÑO", "MODIFICADO", "RUTA"}, rows)
		return nil

	case "search":
		fs := newFlagSet("bdrctl rp search", a.Err)
		var path string
		fs.StringVar(&path, "path", "", "subárbol inicial")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 2 {
			return usageErrorf("uso: bdrctl rp search <rp-id> <query>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		res, err := cli.SearchRestorePointFiles(ctx, fs.Arg(0), fs.Arg(1), path)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, res)
		}
		var rows [][]string
		for _, e := range res.Items {
			rows = append(rows, []string{e.Type, humanBytes(e.Size), e.Path})
		}
		writeTable(a.Out, []string{"TIPO", "TAMAÑO", "RUTA"}, rows)
		return nil

	case "verify":
		fs := newFlagSet("bdrctl rp verify", a.Err)
		var filesPercent int
		var watch bool
		fs.IntVar(&filesPercent, "files-percent", 0, "porcentaje de archivos a verificar por contenido (0-100)")
		fs.BoolVar(&watch, "watch", false, "esperar finalización vía SSE")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl rp verify <rp-id> [--files-percent N] [--watch]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		resp, err := cli.VerifyRestorePoint(ctx, fs.Arg(0), contracts.VerifyRequest{FilesPercent: filesPercent})
		if err != nil {
			return err
		}
		if watch {
			return a.watchJob(ctx, cli, resp.JobID)
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, resp)
		}
		fmt.Fprintf(a.Out, "Verificación encolada: job=%s\n", resp.JobID)
		return nil

	case "restore-files":
		fs := newFlagSet("bdrctl rp restore-files", a.Err)
		var agentRef, dest string
		var items stringList
		var overwrite, inPlace, verify, watch bool
		fs.StringVar(&agentRef, "agent", "", "equipo destino (ID o hostname)")
		fs.StringVar(&dest, "dest", "", "ruta destino en el equipo")
		fs.BoolVar(&overwrite, "overwrite", false, "sobrescribir archivos existentes")
		fs.BoolVar(&inPlace, "in-place", false, "restaurar en ubicación original")
		fs.BoolVar(&verify, "verify", true, "verificar SHA-256 tras restaurar")
		fs.Var(&items, "item", "ruta relativa a restaurar (repetible; vacío = todo)")
		fs.BoolVar(&watch, "watch", false, "esperar finalización vía SSE")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 || agentRef == "" || (dest == "" && !inPlace) {
			return usageErrorf("uso: bdrctl rp restore-files <rp-id> --agent A (--dest DIR | --in-place) [--item RUTA]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		aid, err := resolveAgentID(ctx, cli, agentRef)
		if err != nil {
			return err
		}
		resp, err := cli.RestoreFiles(ctx, contracts.FileRestoreRequest{
			RestorePointID: fs.Arg(0),
			TargetAgentID:  aid,
			Destination:    dest,
			Items:          items,
			InPlace:        inPlace,
			Overwrite:      overwrite,
			Verify:         &verify,
		})
		if err != nil {
			return err
		}
		if watch {
			return a.watchJob(ctx, cli, resp.JobID)
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, resp)
		}
		fmt.Fprintf(a.Out, "Restauración encolada: job=%s\n", resp.JobID)
		return nil

	case "delete", "rm":
		fs := newFlagSet("bdrctl rp delete", a.Err)
		var yes bool
		fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl rp delete <rp-id> [--yes]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id := fs.Arg(0)
		ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Eliminar el restore point %s?", id), yes)
		if err != nil || !ok {
			return err
		}
		if err := cli.DeleteRestorePoint(ctx, id); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Restore point %s eliminado\n", id)
		return nil

	default:
		return usageErrorf("subcomando restore-points desconocido: %s", args[0])
	}
}
