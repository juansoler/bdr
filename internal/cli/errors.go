package cli

import (
	"errors"
	"fmt"

	"github.com/juansoler/bdr/packages/bdrclient"
)

// Códigos de salida de bdrctl.
const (
	ExitOK       = 0
	ExitGeneral  = 1
	ExitUsage    = 2
	ExitAuth     = 3
	ExitNotFound = 4
)

// CodedError asocia un error con un código de salida específico.
type CodedError struct {
	Code int
	Err  error
}

func (e *CodedError) Error() string { return e.Err.Error() }
func (e *CodedError) Unwrap() error { return e.Err }

func usageErrorf(format string, args ...any) error {
	return &CodedError{Code: ExitUsage, Err: fmt.Errorf(format, args...)}
}

func authErrorf(format string, args ...any) error {
	return &CodedError{Code: ExitAuth, Err: fmt.Errorf(format, args...)}
}

func notFoundErrorf(format string, args ...any) error {
	return &CodedError{Code: ExitNotFound, Err: fmt.Errorf(format, args...)}
}

// ExitCodeFor devuelve el código de salida apropiado para err.
func ExitCodeFor(err error) int {
	if err == nil {
		return ExitOK
	}
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce.Code
	}
	var ae *bdrclient.APIError
	if errors.As(err, &ae) {
		switch {
		case ae.IsUnauthorized() || ae.IsForbidden():
			return ExitAuth
		case ae.IsNotFound():
			return ExitNotFound
		}
	}
	return ExitGeneral
}
