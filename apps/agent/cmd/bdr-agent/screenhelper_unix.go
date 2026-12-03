//go:build !windows

// Comando interno `screenhelper`: solo existe en Windows (helper de sesión
// GDI/SendInput). En las demás plataformas no tiene función.
package main

import (
	"fmt"
	"os"
)

func cmdScreenHelper() {
	fmt.Fprintln(os.Stderr, "screenhelper is only available on Windows")
	os.Exit(2)
}
