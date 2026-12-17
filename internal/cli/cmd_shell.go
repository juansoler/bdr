package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/coder/websocket"
	"github.com/juansoler/bdr/packages/contracts"
	"golang.org/x/term"
)

func (a *App) cmdShell(ctx context.Context, args []string) error {
	fs := newFlagSet("bdrctl shell", a.Err)
	var shellName string
	var cols, rows uint
	fs.StringVar(&shellName, "shell", contracts.TerminalShellDefault, "shell remoto (default|bash|zsh|powershell)")
	fs.UintVar(&cols, "cols", 0, "columnas iniciales (0 = autodetectar)")
	fs.UintVar(&rows, "rows", 0, "filas iniciales (0 = autodetectar)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return usageErrorf("%v", err)
	}
	if fs.NArg() < 1 {
		return usageErrorf("uso: bdrctl shell <equipo> [--shell default|bash|zsh|powershell]")
	}

	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	agentID, err := resolveAgentID(ctx, cli, fs.Arg(0))
	if err != nil {
		return err
	}

	var fd int
	isTTY := false
	if f, ok := a.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fd = int(f.Fd())
		isTTY = true
		if cols == 0 || rows == 0 {
			if w, h, gerr := term.GetSize(fd); gerr == nil && w > 0 && h > 0 {
				if cols == 0 {
					cols = uint(w)
				}
				if rows == 0 {
					rows = uint(h)
				}
			}
		}
	}
	if cols == 0 {
		cols = contracts.DefaultTerminalCols
	}
	if rows == 0 {
		rows = contracts.DefaultTerminalRows
	}

	sess, conn, err := cli.DialTerminal(ctx, agentID, contracts.CreateTerminalSessionRequest{
		Shell: shellName,
		Cols:  uint16(cols),
		Rows:  uint16(rows),
	})
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "bye")
		_ = cli.CloseTerminalSession(context.Background(), sess.SessionID, "desconectado")
	}()

	if isTTY {
		oldState, rerr := term.MakeRaw(fd)
		if rerr == nil {
			defer func() { _ = term.Restore(fd, oldState) }()
		}
	}

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var writeMu sync.Mutex
	sendWS := func(typ websocket.MessageType, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.Write(sctx, typ, data)
	}

	if isTTY {
		go watchTTYResize(sctx, fd, func(c, r uint16) {
			payload, _ := json.Marshal(contracts.TerminalResizePayload{Cols: c, Rows: r})
			msg, _ := json.Marshal(contracts.TerminalMessage{
				Type:    contracts.TerminalMsgBrowserResize,
				Payload: payload,
			})
			_ = sendWS(websocket.MessageText, msg)
		})
	}

	// Lector de stdin → WebSocket.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := a.In.Read(buf)
			if n > 0 {
				if werr := sendWS(websocket.MessageBinary, buf[:n]); werr != nil {
					cancel()
					return
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					cancel()
				} else {
					msg, _ := json.Marshal(contracts.TerminalMessage{Type: contracts.TerminalMsgBrowserClose})
					_ = sendWS(websocket.MessageText, msg)
					cancel()
				}
				return
			}
		}
	}()

	// Lector de WebSocket → stdout.
	for {
		typ, data, rerr := conn.Read(sctx)
		if rerr != nil {
			if sctx.Err() != nil {
				return nil
			}
			return nil
		}
		switch typ {
		case websocket.MessageBinary:
			_, _ = a.Out.Write(data)
		case websocket.MessageText:
			var msg contracts.TerminalMessage
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case contracts.TerminalMsgServerExit:
				var p contracts.TerminalExitPayload
				_ = json.Unmarshal(msg.Payload, &p)
				if p.Code != 0 {
					return fmt.Errorf("shell finalizó con código %d", p.Code)
				}
				return nil
			case contracts.TerminalMsgServerClosed:
				return nil
			case contracts.TerminalMsgServerError:
				var p contracts.TerminalErrorPayload
				_ = json.Unmarshal(msg.Payload, &p)
				return fmt.Errorf("error de terminal (%s): %s", p.Code, p.Message)
			}
		}
	}
}

func (a *App) cmdTerminal(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.Out, `Uso: bdrctl terminal <sessions|close>

Subcomandos:
  sessions           Lista sesiones de terminal remota
  close <session-id> Cierra una sesión activa
`)
		return nil
	}
	cli, _, err := a.Client(true)
	if err != nil {
		return err
	}
	switch args[0] {
	case "sessions", "list", "ls":
		list, err := cli.ListTerminalSessions(ctx)
		if err != nil {
			return err
		}
		if a.Format == OutputJSON || a.Format == OutputYAML {
			return writeStructured(a.Out, a.Format, list)
		}
		var rows [][]string
		for _, s := range list.Items {
			rows = append(rows, []string{
				shortID(s.SessionID), s.Hostname, s.Shell, s.State, s.OperatorName, relTime(&s.CreatedAt),
			})
		}
		writeTable(a.Out, []string{"SESSION ID", "EQUIPO", "SHELL", "ESTADO", "OPERADOR", "CREADA"}, rows)
		return nil
	case "close":
		if len(args) < 2 {
			return usageErrorf("uso: bdrctl terminal close <session-id>")
		}
		if err := cli.CloseTerminalSession(ctx, args[1], "cerrada desde bdrctl"); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "Sesión %s cerrada\n", args[1])
		return nil
	default:
		return usageErrorf("subcomando terminal desconocido: %s", args[0])
	}
}
