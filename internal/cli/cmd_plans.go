package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	"go.yaml.in/yaml/v3"
)

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func (a *App) cmdPlans(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl plans <subcomando>

Subcomandos:
  list                                   Lista planes de protección
  get <plan>                             Detalle del plan
  create [flags | -f plan.yaml]          Crea un plan
  update <plan> [flags | -f plan.yaml]   Actualiza un plan
  delete <plan> [--yes]                  Elimina un plan
  validate <plan>                        Valida cron, rutas y retención
  assign <plan> --agent A | --group G    Asigna el plan a un equipo o grupo
  unassign <plan> <assignment-id>        Elimina una asignación
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		list, err := cli.ListPlans(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, p := range list.Items {
				ids = append(ids, p.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, p := range list.Items {
			rows = append(rows, []string{
				shortID(p.ID), p.Name, p.Kind, fmt.Sprintf("%v", p.Enabled),
				p.Schedule, p.Timezone, fmt.Sprintf("%d", len(p.Paths)),
			})
		}
		writeTable(a.Out, []string{"ID", "NOMBRE", "TIPO", "ACTIVO", "CRON", "ZONA", "RUTAS"}, rows)
		return nil

	case "get":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl plans get <plan>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolvePlanID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		p, err := cli.GetPlan(ctx, id)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, p)
		}
		writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
			{"ID", p.ID},
			{"Nombre", p.Name},
			{"Tipo", p.Kind},
			{"Activo", fmt.Sprintf("%v", p.Enabled)},
			{"Cron", p.Schedule},
			{"Rutas", strings.Join(p.Paths, ", ")},
			{"Exclusiones", strings.Join(p.Excludes, ", ")},
		})
		return nil

	case "create":
		fs := newFlagSet("bdrctl plans create", a.Err)
		var file, name, kind, schedule, tz string
		var paths, excludes stringList
		var enabled bool
		fs.StringVar(&file, "f", "", "fichero JSON o YAML con PlanRequest")
		fs.StringVar(&name, "name", "", "nombre del plan")
		fs.StringVar(&kind, "kind", "file", "tipo (file|image)")
		fs.StringVar(&schedule, "schedule", "", "expresión cron")
		fs.StringVar(&tz, "timezone", "", "zona horaria IANA")
		fs.BoolVar(&enabled, "enabled", true, "plan habilitado")
		fs.Var(&paths, "path", "ruta a respaldar (repetible)")
		fs.Var(&excludes, "exclude", "patrón de exclusión (repetible)")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		var req contracts.PlanRequest
		if file != "" {
			if err := readPlanFile(file, &req); err != nil {
				return err
			}
		} else {
			if name == "" {
				return usageErrorf("--name (o -f) es obligatorio")
			}
			req = contracts.PlanRequest{
				Name:     &name,
				Kind:     kind,
				Paths:    paths,
				Excludes: excludes,
				Enabled:  &enabled,
			}
			if schedule != "" {
				req.Schedule = &schedule
			}
			if tz != "" {
				req.Timezone = &tz
			}
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		p, err := cli.CreatePlan(ctx, req)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, p)
		}
		if a.Opts.Quiet {
			fmt.Fprintln(a.Out, p.ID)
			return nil
		}
		fmt.Fprintf(a.Out, "Plan creado: %s (%s)\n", p.Name, p.ID)
		return nil

	case "update":
		fs := newFlagSet("bdrctl plans update", a.Err)
		var file, name, schedule string
		fs.StringVar(&file, "f", "", "fichero JSON o YAML con PlanRequest")
		fs.StringVar(&name, "name", "", "nuevo nombre")
		fs.StringVar(&schedule, "schedule", "", "nueva expresión cron")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl plans update <plan> [flags]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolvePlanID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		var req contracts.PlanRequest
		if file != "" {
			if err := readPlanFile(file, &req); err != nil {
				return err
			}
		} else {
			if name != "" {
				req.Name = &name
			}
			if schedule != "" {
				req.Schedule = &schedule
			}
		}
		p, err := cli.UpdatePlan(ctx, id, req)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, p)
		}
		fmt.Fprintf(a.Out, "Plan actualizado: %s\n", p.Name)
		return nil

	case "delete", "rm":
		fs := newFlagSet("bdrctl plans delete", a.Err)
		var yes bool
		fs.BoolVar(&yes, "yes", false, "confirmar sin preguntar")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl plans delete <plan> [--yes]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolvePlanID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		ok, err := confirmPrompt(a.In, a.Err, fmt.Sprintf("¿Eliminar el plan %s?", id), yes)
		if err != nil || !ok {
			return err
		}
		if err := cli.DeletePlan(ctx, id); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Plan %s eliminado\n", id)
		return nil

	case "validate":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl plans validate <plan>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		id, err := resolvePlanID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		res, err := cli.ValidatePlan(ctx, id)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, res)
		}
		fmt.Fprintf(a.Out, "Válido: %v\n", res.Valid)
		for _, e := range res.Errors {
			fmt.Fprintf(a.Out, "  ERROR: %s\n", e)
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(a.Out, "  AVISO: %s\n", w)
		}
		return nil

	case "assign":
		fs := newFlagSet("bdrctl plans assign", a.Err)
		var agentRef, groupRef string
		fs.StringVar(&agentRef, "agent", "", "ID o hostname del equipo")
		fs.StringVar(&groupRef, "group", "", "ID o nombre del grupo")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 || (agentRef == "" && groupRef == "") {
			return usageErrorf("uso: bdrctl plans assign <plan> (--agent A | --group G)")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		pid, err := resolvePlanID(ctx, cli, fs.Arg(0))
		if err != nil {
			return err
		}
		req := contracts.AssignmentRequest{}
		if agentRef != "" {
			aid, err := resolveAgentID(ctx, cli, agentRef)
			if err != nil {
				return err
			}
			req.TargetType = contracts.TargetAgent
			req.TargetID = aid
		} else {
			gid, err := resolveGroupID(ctx, cli, groupRef)
			if err != nil {
				return err
			}
			req.TargetType = contracts.TargetGroup
			req.TargetID = gid
		}
		as, err := cli.CreatePlanAssignment(ctx, pid, req)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, as)
		}
		fmt.Fprintf(a.Out, "Asignación creada: %s (%s -> %s)\n", as.ID, as.TargetType, as.TargetID)
		return nil

	case "unassign":
		if len(args) < 3 {
			return usageErrorf("uso: bdrctl plans unassign <plan> <assignment-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		pid, err := resolvePlanID(ctx, cli, args[1])
		if err != nil {
			return err
		}
		if err := cli.DeletePlanAssignment(ctx, pid, args[2]); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Asignación %s eliminada\n", args[2])
		return nil

	default:
		return usageErrorf("subcomando plans desconocido: %s", args[0])
	}
}

func readPlanFile(path string, out *contracts.PlanRequest) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("leer %s: %w", path, err)
	}
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		return json.Unmarshal(raw, out)
	}
	// yaml.v3 acepta también JSON válido, pero convertimos vía map para respetar tags json.
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return err
	}
	jb, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(jb, out)
}
