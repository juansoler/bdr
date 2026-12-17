package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/juansoler/bdr/packages/contracts"
)

func (a *App) cmdTokens(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl tokens <subcomando>

Subcomandos:
  list [--mine]                                   Lista tokens (admin o personales con --mine)
  create --name NOMBRE [--role R] [--ttl-days D]  Crea un token de integración (admin)
  revoke <token-id> [--mine]                      Revoca un token
`)
		return nil
	}
	switch args[0] {
	case "list", "ls":
		fs := newFlagSet("bdrctl tokens list", a.Err)
		var mine bool
		fs.BoolVar(&mine, "mine", false, "listar solo mis tokens personales (/auth/tokens)")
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
		var list *contracts.APITokenList
		if mine {
			list, err = cli.ListSelfTokens(ctx)
		} else {
			list, err = cli.ListAPITokens(ctx)
		}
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
			rows = append(rows, []string{
				shortID(t.ID), t.Name, t.Prefix + "…", t.Role,
				formatTokenState(t), relTime(t.LastUsedAt),
			})
		}
		writeTable(a.Out, []string{"ID", "NOMBRE", "PREFIJO", "ROL", "ESTADO", "ÚLTIMO USO"}, rows)
		return nil

	case "create":
		fs := newFlagSet("bdrctl tokens create", a.Err)
		var name, role string
		var ttlDays int
		fs.StringVar(&name, "name", "", "nombre del token")
		fs.StringVar(&role, "role", "operator", "rol (viewer|operator|admin)")
		fs.IntVar(&ttlDays, "ttl-days", 90, "caducidad en días (0 = sin caducidad)")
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
		res, err := cli.CreateAPIToken(ctx, contracts.APITokenRequest{
			Name:             name,
			Role:             role,
			ExpiresInSeconds: ttlDays * 86400,
		})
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
		fmt.Fprintf(a.Out, "Token creado (%s · rol=%s):\n  %s\n", res.ID, res.Role, res.Token)
		return nil

	case "revoke", "rm", "delete":
		fs := newFlagSet("bdrctl tokens revoke", a.Err)
		var mine bool
		fs.BoolVar(&mine, "mine", false, "revocar token personal (/auth/tokens)")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if fs.NArg() < 1 {
			return usageErrorf("uso: bdrctl tokens revoke <token-id> [--mine]")
		}
		cli, _, err := a.Client(true)
		if err != nil {
			return err
		}
		if mine {
			err = cli.RevokeSelfToken(ctx, fs.Arg(0))
		} else {
			err = cli.RevokeAPIToken(ctx, fs.Arg(0))
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Token %s revocado\n", fs.Arg(0))
		return nil

	default:
		return usageErrorf("subcomando tokens desconocido: %s", args[0])
	}
}

func (a *App) cmdAudit(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl audit <subcomando>

Subcomandos:
  list [--action A] [--limit N]  Lista eventos de auditoría (admin)
  verify                         Verifica integridad SHA-256 de la cadena
  export                         Exporta auditoría en JSONL
`)
		return nil
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	switch args[0] {
	case "list", "ls":
		fs := newFlagSet("bdrctl audit list", a.Err)
		var action string
		var limit int
		fs.StringVar(&action, "action", "", "filtrar por acción")
		fs.IntVar(&limit, "limit", 50, "límite")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		list, err := cli.ListAudit(ctx, action, limit)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		var rows [][]string
		for _, ev := range list.Items {
			rows = append(rows, []string{
				fmt.Sprintf("%d", ev.Seq), fmtTime(ev.At), ev.ActorName, ev.Action,
				ev.TargetType + ":" + shortID(ev.TargetID), ev.Result,
			})
		}
		writeTable(a.Out, []string{"SEQ", "FECHA", "ACTOR", "ACCIÓN", "OBJETIVO", "RESULTADO"}, rows)
		return nil

	case "verify":
		res, err := cli.VerifyAudit(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, res)
		}
		fmt.Fprintf(a.Out, "Auditoría OK=%v (eventos=%d, rango=%d..%d)\n", res.OK, res.Events, res.FirstSeq, res.LastSeq)
		if !res.OK {
			return fmt.Errorf("cadena corrupta en seq %d: %s", res.BrokenAt, res.BrokenWhy)
		}
		return nil

	case "export":
		raw, err := cli.DoRaw(ctx, "GET", "/api/v1/admin/audit/export", nil, nil)
		if err != nil {
			return err
		}
		_, err = a.Out.Write(raw.Body)
		return err

	default:
		return usageErrorf("subcomando audit desconocido: %s", args[0])
	}
}

func (a *App) cmdConfig(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl config <export|import>

Subcomandos:
  export [-o fichero.json]   Exporta snapshot de configuración del servidor
  import -f fichero.json     Restaura configuración desde snapshot JSON
`)
		return nil
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	switch args[0] {
	case "export":
		snap, err := cli.ExportConfig(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(a.Out, string(snap))
		return err

	case "import":
		fs := newFlagSet("bdrctl config import", a.Err)
		var file string
		fs.StringVar(&file, "f", "", "fichero JSON de configuración")
		if err := fs.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return usageErrorf("%v", err)
		}
		if file == "" {
			return usageErrorf("-f es obligatorio")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		res, err := cli.ImportConfig(ctx, json.RawMessage(raw))
		if err != nil {
			return err
		}
		return writeStructured(a.Out, OutputJSON, res)

	default:
		return usageErrorf("subcomando config desconocido: %s", args[0])
	}
}
