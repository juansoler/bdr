package proxmox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/juansoler/bdr/packages/logging"
)

// CmdRunner abstracts external command execution for testability.
type CmdRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)
	Stream(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error
	LookPath(file string) (string, error)
}

// OSRunner executes real OS commands via os/exec.
type OSRunner struct{}

func (OSRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

func (OSRunner) Stream(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func (OSRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Env holds injectable paths, command runner, logger, and clock for internal/proxmox.
type Env struct {
	PVEDir      string
	EtcDir      string
	LockPath    string
	RollbackDir string
	TempDir     string
	Runner      CmdRunner
	Logger      *logging.Logger
	Now         func() time.Time
	Hostname    func() (string, error)
}

// DefaultEnv returns production defaults for a Proxmox VE host.
func DefaultEnv() Env {
	return Env{
		PVEDir:      "/etc/pve",
		EtcDir:      "/etc",
		LockPath:    "/var/lock/bdr-pve.lock",
		RollbackDir: "/var/backups",
		TempDir:     os.TempDir(),
		Runner:      OSRunner{},
		Logger:      logging.New("info"),
		Now:         func() time.Time { return time.Now().UTC() },
		Hostname:    os.Hostname,
	}
}

func (e Env) withDefaults() Env {
	d := DefaultEnv()
	if e.PVEDir == "" {
		e.PVEDir = d.PVEDir
	}
	if e.EtcDir == "" {
		e.EtcDir = d.EtcDir
	}
	if e.LockPath == "" {
		e.LockPath = d.LockPath
	}
	if e.RollbackDir == "" {
		e.RollbackDir = d.RollbackDir
	}
	if e.TempDir == "" {
		e.TempDir = d.TempDir
	}
	if e.Runner == nil {
		e.Runner = d.Runner
	}
	if e.Logger == nil {
		e.Logger = logging.NewWithWriter(io.Discard, "info")
	}
	if e.Now == nil {
		e.Now = d.Now
	}
	if e.Hostname == nil {
		e.Hostname = d.Hostname
	}
	return e
}

func runCmdString(ctx context.Context, runner CmdRunner, name string, args ...string) (string, error) {
	out, errOut, err := runner.Run(ctx, name, args...)
	if err != nil {
		msg := bytes.TrimSpace(errOut)
		if len(msg) == 0 {
			msg = bytes.TrimSpace(out)
		}
		if len(msg) > 0 {
			return string(out), fmt.Errorf("%s: %w (%s)", name, err, string(msg))
		}
		return string(out), fmt.Errorf("%s: %w", name, err)
	}
	return string(out), nil
}
