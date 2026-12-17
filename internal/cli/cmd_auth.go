package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
	"golang.org/x/term"
)

func newFlagSet(name string, out interface{ Write([]byte) (int, error) }) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	return fs
}

func (a *App) cmdLogin(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl login", a.Err)
	var (
		email     string
		password  string
		tokenName string
		ttlDays   int
	)
	fs.StringVar(&email, "email", "", "email del usuario")
	fs.StringVar(&password, "password", "", "contraseña (opcional; si se omite se pide sin eco)")
	fs.StringVar(&tokenName, "token-name", "", "nombre del token personal creado en el servidor")
	fs.IntVar(&ttlDays, "ttl-days", 90, "caducidad del token personal en días (1-365)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}

	rc := resolveConnection(a.Opts, a.Config)
	if rc.URL == "" {
		if f, ok := a.In.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) {
			return authErrorf("falta --url (o BDR_URL)")
		}
		v, err := a.promptLine("URL del servidor (ej. https://bdr.example): ")
		if err != nil {
			return err
		}
		rc.URL = strings.TrimSpace(v)
	}

	cli, err := bdrclient.New(bdrclient.Config{
		BaseURL:            rc.URL,
		Token:              rc.Token,
		Timeout:            a.Opts.Timeout,
		CAFile:             rc.CAFile,
		InsecureSkipVerify: rc.Insecure,
	})
	if err != nil {
		return err
	}

	// Modo 1: ya se pasó un token (--token o BDR_TOKEN).
	if rc.Token != "" {
		me, err := cli.Me(ctx)
		if err != nil {
			return err
		}
		a.Config.Profiles[rc.ProfileName] = Profile{
			URL:      cli.BaseURL(),
			Token:    rc.Token,
			CAFile:   rc.CAFile,
			Insecure: rc.Insecure,
			Email:    me.User.Email,
			Role:     me.User.Role,
		}
		a.Config.CurrentProfile = rc.ProfileName
		if err := SaveConfig(a.Opts.ConfigPath, a.Config); err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, me)
		}
		fmt.Fprintf(a.Out, "Sesión guardada en perfil %q (%s · rol=%s)\n", rc.ProfileName, me.User.Email, me.User.Role)
		return nil
	}

	// Modo 2: login interactivo por email + contraseña + TOTP → token personal.
	if email == "" {
		v, err := a.promptLine("Email: ")
		if err != nil {
			return err
		}
		email = strings.TrimSpace(v)
	}
	if email == "" {
		return usageErrorf("email obligatorio")
	}
	if password == "" {
		p, err := a.promptSecret("Contraseña: ")
		if err != nil {
			return err
		}
		password = p
	}
	if tokenName == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "cli"
		}
		tokenName = "bdrctl-" + host
	}
	ttlSecs := ttlDays * 86400
	if ttlSecs <= 0 {
		ttlSecs = 90 * 86400
	}

	created, me, err := cli.LoginAndMintToken(ctx, email, password, func() (string, string, error) {
		code, err := a.promptLine("Código TOTP (o recovery code): ")
		if err != nil {
			return "", "", err
		}
		code = strings.TrimSpace(code)
		if strings.Contains(code, "-") {
			return "", code, nil
		}
		return code, "", nil
	}, tokenName, ttlSecs)
	if err != nil {
		return err
	}

	a.Config.Profiles[rc.ProfileName] = Profile{
		URL:      cli.BaseURL(),
		Token:    created.Token,
		TokenID:  created.ID,
		CAFile:   rc.CAFile,
		Insecure: rc.Insecure,
		Email:    me.User.Email,
		Role:     me.User.Role,
	}
	a.Config.CurrentProfile = rc.ProfileName
	if err := SaveConfig(a.Opts.ConfigPath, a.Config); err != nil {
		return err
	}

	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, map[string]any{
			"profile": rc.ProfileName,
			"email":   me.User.Email,
			"role":    me.User.Role,
			"token":   created.APITokenView,
		})
	}
	fmt.Fprintf(a.Out, "Conectado a %s como %s (rol=%s, perfil=%q, token=%s…)\n",
		cli.BaseURL(), me.User.Email, me.User.Role, rc.ProfileName, created.Prefix)
	return nil
}

func (a *App) cmdLogout(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl logout", a.Err)
	var revoke bool
	fs.BoolVar(&revoke, "revoke", false, "revoca el token personal en el servidor antes de limpiar el perfil")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}

	rc := resolveConnection(a.Opts, a.Config)
	prof, exists := a.Config.Profiles[rc.ProfileName]
	if revoke && rc.URL != "" && rc.Token != "" {
		cli, err := bdrclient.New(bdrclient.Config{
			BaseURL:            rc.URL,
			Token:              rc.Token,
			Timeout:            a.Opts.Timeout,
			CAFile:             rc.CAFile,
			InsecureSkipVerify: rc.Insecure,
		})
		if err == nil {
			targetID := prof.TokenID
			if targetID == "" {
				targetID = "current"
			}
			if rerr := cli.RevokeSelfToken(ctx, targetID); rerr != nil {
				fmt.Fprintf(a.Err, "aviso: no se pudo revocar en el servidor: %v\n", rerr)
			}
		}
	}
	if exists {
		prof.Token = ""
		prof.TokenID = ""
		a.Config.Profiles[rc.ProfileName] = prof
		if err := SaveConfig(a.Opts.ConfigPath, a.Config); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.Out, "Credencial eliminada del perfil %q\n", rc.ProfileName)
	return nil
}

func (a *App) cmdWhoami(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl whoami", a.Err)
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
	me, err := cli.Me(ctx)
	if err != nil {
		return err
	}
	if a.Format == OutputJSON || a.Format == OutputYAML {
		return writeStructured(a.Out, a.Format, me)
	}
	if a.Opts.Quiet {
		fmt.Fprintln(a.Out, me.User.ID)
		return nil
	}
	writeTable(a.Out, []string{"CAMPO", "VALOR"}, [][]string{
		{"Perfil", rc.ProfileName},
		{"Servidor", rc.URL},
		{"Usuario", me.User.Email},
		{"Rol", me.User.Role},
		{"Método", me.Session.AuthMethod},
		{"Permisos", strings.Join(me.Permissions, ", ")},
	})
	return nil
}

func (a *App) cmdContext(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, "Uso: bdrctl context <list|use|current|delete> [nombre]\n")
		return nil
	}
	switch args[0] {
	case "current":
		fmt.Fprintln(a.Out, a.Config.CurrentProfile)
		return nil
	case "list", "ls":
		names := make([]string, 0, len(a.Config.Profiles))
		for k := range a.Config.Profiles {
			names = append(names, k)
		}
		sort.Strings(names)
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, a.Config)
		}
		if a.Opts.Quiet {
			writeIDs(a.Out, names)
			return nil
		}
		rows := make([][]string, 0, len(names))
		for _, k := range names {
			p := a.Config.Profiles[k]
			cur := ""
			if k == a.Config.CurrentProfile {
				cur = "*"
			}
			hasTok := "no"
			if p.Token != "" {
				hasTok = "sí"
			}
			rows = append(rows, []string{cur, k, p.URL, p.Email, p.Role, hasTok})
		}
		writeTable(a.Out, []string{"ACTIVO", "PERFIL", "URL", "USUARIO", "ROL", "TOKEN"}, rows)
		return nil
	case "use":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl context use <perfil>")
		}
		name := args[1]
		if _, ok := a.Config.Profiles[name]; !ok {
			return notFoundErrorf("perfil %q no existe", name)
		}
		a.Config.CurrentProfile = name
		if err := SaveConfig(a.Opts.ConfigPath, a.Config); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Perfil activo: %s\n", name)
		return nil
	case "delete", "rm":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl context delete <perfil>")
		}
		name := args[1]
		if _, ok := a.Config.Profiles[name]; !ok {
			return notFoundErrorf("perfil %q no existe", name)
		}
		delete(a.Config.Profiles, name)
		if a.Config.CurrentProfile == name {
			a.Config.CurrentProfile = "default"
		}
		if err := SaveConfig(a.Opts.ConfigPath, a.Config); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Perfil %q eliminado\n", name)
		return nil
	default:
		return usageErrorf("subcomando context desconocido: %s", args[0])
	}
}

func (a *App) promptLine(prompt string) (string, error) {
	fmt.Fprint(a.Err, prompt)
	sc := bufio.NewScanner(a.In)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("entrada cancelada")
	}
	return sc.Text(), nil
}

func (a *App) promptSecret(prompt string) (string, error) {
	fmt.Fprint(a.Err, prompt)
	if f, ok := a.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(a.Err)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	sc := bufio.NewScanner(a.In)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("entrada cancelada")
	}
	return sc.Text(), nil
}

func formatTokenState(t contracts.APITokenView) string {
	if t.RevokedAt != nil {
		return "revocado"
	}
	if t.ExpiresAt != nil && t.ExpiresAt.Before(time.Now()) {
		return "caducado"
	}
	return "activo"
}
