package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
)

func (a *App) cmdAPI(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl api", a.Err)
	var data, file string
	var headers stringList
	var includeHeaders, rawOut bool
	fs.StringVar(&data, "d", "", "cuerpo JSON inline")
	fs.StringVar(&file, "f", "", "fichero con el cuerpo (@- o ruta)")
	fs.Var(&headers, "H", "cabecera extra Key:Value (repetible)")
	fs.BoolVar(&includeHeaders, "i", false, "incluir cabeceras HTTP de respuesta")
	fs.BoolVar(&rawOut, "raw", false, "no reformatear JSON de salida")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 2 {
		return usageErrorf("uso: bdrctl api <METHOD> <PATH> [-d JSON | -f FILE] [-H Key:Value]")
	}

	method := strings.ToUpper(strings.TrimSpace(fs.Arg(0)))
	path := strings.TrimSpace(fs.Arg(1))
	if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "http") {
		path = "/api/v1/" + strings.TrimPrefix(path, "/")
	}

	var body io.Reader
	if data != "" {
		body = strings.NewReader(data)
	} else if file != "" {
		if file == "-" || file == "@-" {
			b, err := io.ReadAll(a.In)
			if err != nil {
				return err
			}
			body = bytes.NewReader(b)
		} else {
			b, err := os.ReadFile(strings.TrimPrefix(file, "@"))
			if err != nil {
				return err
			}
			body = bytes.NewReader(b)
		}
	}

	hdr := http.Header{}
	for _, h := range headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			return usageErrorf("cabecera inválida %q (usa Key:Value)", h)
		}
		hdr.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	resp, err := cli.DoRaw(ctx, method, path, hdr, body)
	if resp != nil && includeHeaders {
		fmt.Fprintf(a.Out, "HTTP %d\n", resp.Status)
		keys := make([]string, 0, len(resp.Headers))
		for k := range resp.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(a.Out, "%s: %s\n", k, strings.Join(resp.Headers[k], ", "))
		}
		fmt.Fprintln(a.Out)
	}
	if err != nil {
		return err
	}
	if len(resp.Body) == 0 {
		return nil
	}
	if !rawOut && json.Valid(resp.Body) {
		var buf bytes.Buffer
		if json.Indent(&buf, resp.Body, "", "  ") == nil {
			_, _ = a.Out.Write(buf.Bytes())
			fmt.Fprintln(a.Out)
			return nil
		}
	}
	_, err = a.Out.Write(resp.Body)
	return err
}

func (a *App) cmdCompletion(_ context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, "Uso: bdrctl completion <bash|zsh|fish|powershell>\n")
		return nil
	}
	cmds := "login logout whoami context status version agents groups plans jobs restore-points rp alerts storage tokens audit config shell terminal api completion"
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Fprintf(a.Out, `_bdrctl_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "${cur}") )
  fi
}
complete -F _bdrctl_completions bdrctl
`, cmds)
		return nil
	case "zsh":
		fmt.Fprintf(a.Out, `#compdef bdrctl
_bdrctl() {
  local -a commands
  commands=(%s)
  _describe 'command' commands
}
_bdrctl "$@"
`, cmds)
		return nil
	case "fish":
		for _, c := range strings.Fields(cmds) {
			fmt.Fprintf(a.Out, "complete -c bdrctl -f -n '__fish_use_subcommand' -a '%s'\n", c)
		}
		return nil
	case "powershell", "pwsh":
		quoted := "'" + strings.Join(strings.Fields(cmds), "','") + "'"
		fmt.Fprintf(a.Out, `Register-ArgumentCompleter -Native -CommandName bdrctl -ScriptBlock {
  param($wordToComplete, $commandAst, $cursorPosition)
  @(%s) | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
  }
}
`, quoted)
		return nil
	default:
		return usageErrorf("shell no soportado %q (usa bash|zsh|fish|powershell)", args[0])
	}
}
