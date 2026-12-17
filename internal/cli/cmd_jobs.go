package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
)

func (a *App) cmdJobs(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl jobs <subcomando>

Subcomandos:
  list                   Lista trabajos (--agent, --state, --plan, --limit)
  get <job-id>           Detalle de un trabajo
  events <job-id>        Lista eventos de progreso del trabajo
  watch <job-id>         Sigue el progreso en tiempo real (SSE)
  cancel <job-id>        Solicita cancelación cooperativa
  retry <job-id>         Reintenta un trabajo fallido o cancelado
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		fs := newFlagSet("bdrctl jobs list", a.Err)
		var agentRef, state, planRef string
		var limit int
		fs.StringVar(&agentRef, "agent", "", "filtrar por equipo (ID o hostname)")
		fs.StringVar(&state, "state", "", "filtrar por estado")
		fs.StringVar(&planRef, "plan", "", "filtrar por plan")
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
		f := bdrclient.JobFilter{State: state, Limit: limit}
		if agentRef != "" {
			aid, err := resolveAgentID(ctx, cli, agentRef)
			if err != nil {
				return err
			}
			f.AgentID = aid
		}
		if planRef != "" {
			pid, err := resolvePlanID(ctx, cli, planRef)
			if err != nil {
				return err
			}
			f.PlanID = pid
		}
		list, err := cli.ListJobs(ctx, f)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		if a.Opts.Quiet {
			var ids []string
			for _, j := range list.Items {
				ids = append(ids, j.ID)
			}
			writeIDs(a.Out, ids)
			return nil
		}
		var rows [][]string
		for _, j := range list.Items {
			rows = append(rows, []string{
				shortID(j.ID), j.Type, j.State, fmt.Sprintf("%d%%", j.Progress),
				shortID(j.AgentID), relTime(&j.CreatedAt), j.Message,
			})
		}
		writeTable(a.Out, []string{"ID", "TIPO", "ESTADO", "PROG.", "AGENTE", "CREADO", "MENSAJE"}, rows)
		return nil

	case "get":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl jobs get <job-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		j, err := cli.GetJob(ctx, args[1])
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, j)
		}
		writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
			{"ID", j.ID},
			{"Tipo", j.Type},
			{"Estado", j.State},
			{"Agente", j.AgentID},
			{"Progreso", fmt.Sprintf("%d%% (%s / %s)", j.Progress, humanBytes(j.BytesDone), humanBytes(j.BytesTotal))},
			{"Mensaje", j.Message},
			{"Error", j.ErrorMessage},
			{"Creado", fmtTime(j.CreatedAt)},
		})
		return nil

	case "events":
		fs := newFlagSet("bdrctl jobs events", a.Err)
		var after int
		fs.IntVar(&after, "after", 0, "secuencia posterior a la que consultar")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl jobs events <job-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		evList, err := cli.GetJobEvents(ctx, fs.Arg(0), after)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, evList)
		}
		var rows [][]string
		for _, ev := range evList.Items {
			rows = append(rows, []string{
				fmt.Sprintf("%d", ev.Seq), fmtTime(ev.At), ev.Kind,
				fmt.Sprintf("%d%%", ev.Percent), ev.Message,
			})
		}
		writeTable(a.Out, []string{"SEQ", "HORA", "TIPO", "PROG.", "MENSAJE"}, rows)
		return nil

	case "watch":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl jobs watch <job-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		return a.watchJob(ctx, cli, args[1])

	case "cancel":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl jobs cancel <job-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		if err := cli.CancelJob(ctx, args[1]); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Cancelación solicitada para job %s\n", args[1])
		return nil

	case "retry":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl jobs retry <job-id>")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		resp, err := cli.RetryJob(ctx, args[1])
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, resp)
		}
		fmt.Fprintf(a.Out, "Nuevo job encolado: %s (%s)\n", resp.JobID, resp.State)
		return nil

	default:
		return usageErrorf("subcomando jobs desconocido: %s", args[0])
	}
}

func (a *App) watchJob(ctx context.Context, cli *bdrclient.Client, jobID string) error {
	finalState, err := cli.WatchJobEvents(ctx, jobID, 0, func(ev contracts.JobEvent) {
		if a.Format == OutputJSON {
			_ = writeStructured(a.Out, OutputJSON, ev)
			return
		}
		if !a.Opts.Quiet {
			fmt.Fprintf(a.Out, "[%s] #%d %s (%d%%) %s\n",
				ev.At.Local().Format("15:04:05"), ev.Seq, ev.Kind, ev.Percent, ev.Message)
		}
	})
	if err != nil {
		return err
	}
	if a.Format != OutputJSON && !a.Opts.Quiet {
		fmt.Fprintf(a.Out, "Job %s finalizado: %s\n", jobID, finalState)
	}
	if finalState != contracts.JobSucceeded {
		return fmt.Errorf("job %s terminó en estado %s", jobID, finalState)
	}
	return nil
}
