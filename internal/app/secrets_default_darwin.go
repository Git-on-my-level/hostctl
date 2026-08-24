//go:build darwin

package app

import (
	"hostctl/internal/secrets"
	"hostctl/internal/secrets/darwinkeychain"
)

func defaultSecretsAdapter() secrets.Adapter { return darwinkeychain.New() }
