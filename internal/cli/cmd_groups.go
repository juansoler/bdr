package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/juansoler/bdr/packages/contracts"
)

func (a *App) cmdGroups(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl groups <subcomando>

Subcomandos:
  list                            Lista grupos
  get <grupo>                     Detalle del grupo
  create --name NOMBRE            Crea un grupo
  update <grupo>                  Modifica un grupo
  delete <grupo> [--yes]          Elimina un grupo
  members <grupo>                 Lista equipos miembros
  add-member <grupo> <equipo>     Añade un equipo al grupo
  remove-member <grupo> <equipo>  Quita un equipo del grupo
  maintenance <grupo> --minutes N Configura mantenimiento del grupo
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		list, err := cli.ListGroups(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, g := range list.Items {
				ids = append(ids, g.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, g := range list.Items {
			rows = append(rows, []string{
				shortID(g.ID), g.Name, fmt.Sprintf("%d", len(g.MemberIDs)),
				fmt.Sprintf("%d", len(g.PlanIDs)), fmt.Sprintf("%v", g.InMaintenance),
			})
		}
		writeTable(a.Out, []string{"ID", "NOMBRE", "MIEMBROS", "PLANES", "MANTENIMIENTO"}, rows)
		return nil

	case "get":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl groups get <grupo>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolveGroupID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		g, err := cli.GetGroup(ctx, id)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, g)
		}
		writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
			{"ID", g.ID},
			{"Nombre", g.Name},
			{"Descripción", g.Description},
			{"Miembros", fmt.Sprintf("%d", len(g.MemberIDs))},
			{"Planes", fmt.Sprintf("%d", len(g.PlanIDs))},
			{"En mantenimiento", fmt.Sprintf("%v", g.InMaintenance)},
		})
		return nil

	case "create":
		fs := newFlagSet("bdrctl groups create", a.Err)
		var name, desc, parent string
		fs.StringVar(&name, "name", "", "nombre del grupo")
		fs.StringVar(&desc, "description", "", "descripción")
		fs.StringVar(&parent, "parent", "", "ID grupo padre")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if name == "" {
			return usageErrorf("--name es obligatorio")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		req := contracts.GroupRequest{Name: &name}
		if desc != "" {
			req.Description = &desc
		}
		if parent != "" {
			req.ParentID = &parent
		}
		g, err := cli.CreateGroup(ctx, req)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, g)
		}
		if a.Opts.Quiet {
			fmt.Fprintln(a.Out, g.ID)
			return nil
		}
		fmt.Fprintf(a.Out, "Grupo creado: %s (%s)\n", g.Name, g.ID)
		return nil

	case "update":
		fs := newFlagSet("bdrctl groups update", a.Err)
		var name, desc string
		fs.StringVar(&name, "name", "", "nuevo nombre")
		fs.StringVar(&desc, "description", "", "nueva descripción")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl groups update <grupo> [--name ...] [--description ...]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolveGroupID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		var req contracts.GroupRequest
		if name != "" {
			req.Name = &name
		}
		if desc != "" {
			req.Description = &desc
		}
		g, err := cli.UpdateGroup(ctx, id, req)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, g)
		}
		fmt.Fprintf(a.Out, "Grupo actualizado: %s\n", g.Name)
		return nil

	case "delete", "rm":
		fs := newFlagSet("bdrctl groups delete", a.Err)
		var yes bool
		fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl groups delete <grupo> [--yes]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolveGroupID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Eliminar el grupo %s?", id), yes)
		if err != nil || !ok {
			return err
		}
		if err := cli.DeleteGroup(ctx, id); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Grupo %s eliminado\n", id)
		return nil

	case "members":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl groups members <grupo>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolveGroupID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		list, err := cli.ListGroupMembers(ctx, id)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		var rows [][]string
		for _, ag := range list.Items {
			rows = append(rows, []string{shortID(ag.ID), ag.Hostname, ag.OSFamily + "/" + ag.Arch, ag.Status})
		}
		writeTable(a.Out, []string{"ID", "HOSTNAME", "PLATAFORMA", "ESTADO"}, rows)
		return nil

	case "add-member":
		if len(args) < 3 {
			return usageErrorf("uso: bdrctl groups add-member <grupo> <equipo>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		gid, err := resolveGroupID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		aid, err := resolveAgentID(ctx, cli, args[2])
		if err != nil {
			return err
		}
		if err := cli.AddGroupMember(ctx, gid, aid); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Equipo %s añadido al grupo %s\n", aid, gid)
		return nil

	case "remove-member":
		if len(args) < 3 {
			return usageErrorf("uso: bdrctl groups remove-member <grupo> <equipo>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		gid, err := resolveGroupID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		aid, err := resolveAgentID(ctx, cli, args[2])
		if err != nil {
			return err
		}
		if err := cli.RemoveGroupMember(ctx, gid, aid); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Equipo %s quitado del grupo %s\n", aid, gid)
		return nil

	case "maintenance":
		fs := newFlagSet("bdrctl groups maintenance", a.Err)
		var minutes int
		var reason string
		fs.IntVar(&minutes, "minutes", 60, "duración en minutos (0 para desactivar)")
		fs.StringVar(&reason, "reason", "", "motivo")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl groups maintenance <grupo> --minutes N")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		gid, err := resolveGroupID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		g, err := cli.SetGroupMaintenance(ctx, gid, contracts.MaintenanceRequest{
			DurationMinutes: minutes, Reason: reason,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Mantenimiento de grupo %s: in_maintenance=%v\n", g.Name, g.InMaintenance)
		return nil

	default:
		return usageErrorf("subcomando groups desconocido: %s", args[0])
	}
}
