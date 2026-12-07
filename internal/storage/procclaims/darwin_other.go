//go:build !darwin

package procclaims

import (
	"context"
	"errors"
)

func ScanDarwin(context.Context, string) (bool, error) {
	return false, errors.New("Darwin process metadata is unavailable on this platform")
}
