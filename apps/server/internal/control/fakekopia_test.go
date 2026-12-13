// fakekopia_test.go — helper para construir un binario «kopia» falso
// multiplataforma. Los scripts POSIX (#!/bin/sh) que se usaban antes no se
// ejecutan en Windows y dejaban los tests de storage/KRS en rojo en esa
// plataforma; este fake se compila con el propio toolchain de Go.
package control_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// fakeKopiaSource genera el main.go del fake con las rutas incrustadas
// (el binario lo lanza KopiaControl, sin env inyectable):
//   - logPath: fichero donde se registra cada invocación («» = no loguea).
//   - usersPath: simula `server users list/add/set/delete` («» = no).
//   - failConnect: `repository connect` sale 1.
func fakeKopiaSource(logPath, usersPath string, failConnect bool) string {
	var b strings.Builder
	b.WriteString("package main\n\nimport (\n\t\"fmt\"\n")
	if usersPath != "" {
		b.WriteString("\t\"encoding/json\"\n")
	}
	b.WriteString("\t\"os\"\n\t\"strings\"\n)\n\n")
	b.WriteString("const logPath = " + strconv.Quote(logPath) + "\n")
	b.WriteString("const usersPath = " + strconv.Quote(usersPath) + "\n\n")
	b.WriteString("func main() {\n\targs := os.Args[1:]\n\tjoined := strings.Join(args, \" \")\n")
	if logPath != "" {
		b.WriteString(`	if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "%s\n", joined)
		f.Close()
	}
`)
	}
	if failConnect {
		b.WriteString(`	for _, a := range args {
		if a == "connect" {
			fmt.Fprintln(os.Stderr, "ERROR: invalid repository password")
			os.Exit(1)
		}
	}
`)
	}
	if usersPath != "" {
		b.WriteString(`	if hasUsers(args) {
		handleUsers(args)
		return
	}
`)
	}
	b.WriteString("}\n\n")
	if usersPath != "" {
		b.WriteString(`func hasUsers(args []string) bool {
	for _, a := range args {
		if a == "users" {
			return true
		}
	}
	return false
}

// handleUsers simula el ciclo de vida de usuarios del repositorio Kopia:
// list devuelve [{"username":u}], add/set añaden y delete filtra.
func handleUsers(args []string) {
	verb := ""
	for i, a := range args {
		if a == "users" && i+1 < len(args) {
			verb = args[i+1]
		}
	}
	switch verb {
	case "list":
		users := readUsers()
		out := make([]string, 0, len(users))
		for _, u := range users {
			j, _ := json.Marshal(map[string]string{"username": u})
			out = append(out, string(j))
		}
		fmt.Println("[" + strings.Join(out, ",") + "]")
	case "add", "set":
		for _, a := range args {
			if strings.Contains(a, "@") {
				appendUser(a)
			}
		}
	case "delete":
		removeUser(args)
	}
}

func readUsers() []string {
	data, err := os.ReadFile(usersPath)
	if err != nil {
		return nil
	}
	var users []string
	for _, line := range strings.Split(string(data), "\n") {
		if u := strings.TrimSpace(line); u != "" {
			users = append(users, u)
		}
	}
	return users
}

func appendUser(user string) {
	f, err := os.OpenFile(usersPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%s\n", user)
	f.Close()
}

func removeUser(args []string) {
	del := ""
	for _, a := range args {
		if strings.Contains(a, "@") {
			del = a
		}
	}
	f, err := os.Create(usersPath)
	if err != nil {
		return
	}
	for _, u := range readUsers() {
		if u != del {
			fmt.Fprintf(f, "%s\n", u)
		}
	}
	f.Close()
}
`)
	}
	return b.String()
}

// buildFakeKopia compila el fake y devuelve (binario, log de llamadas,
// fichero de usuarios).
func buildFakeKopia(t *testing.T, failConnect, users bool) (bin, callsLog, usersFile string) {
	t.Helper()
	dir := t.TempDir()
	callsLog = filepath.Join(dir, "calls.log")
	usersFile = filepath.Join(dir, "users.txt")
	bin = filepath.Join(dir, "fake-kopia")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildFakeKopiaAt(t, bin, callsLog, usersFile, failConnect, users)
	return bin, callsLog, usersFile
}

// buildFakeKopiaAt compila el fake en una ruta concreta (para los tests que
// reemplazan el binario a mitad de caso conservando el mismo calls.log).
func buildFakeKopiaAt(t *testing.T, bin, callsLog, usersFile string, failConnect, users bool) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte(fakeKopiaSource(callsLog, usersPathFor(users, usersFile), failConnect)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compilar fake-kopia: %v\n%s", err, out)
	}
}

func usersPathFor(users bool, usersFile string) string {
	if users {
		return usersFile
	}
	return ""
}
