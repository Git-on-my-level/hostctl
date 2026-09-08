//go:build darwin

package app

import (
	"hostctl/internal/secrets"
	"hostctl/internal/secrets/darwinstore"
)

func defaultSecretsAdapter() secrets.Adapter { return darwinstore.New() }
