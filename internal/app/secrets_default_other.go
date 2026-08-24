//go:build !darwin && !linux

package app

import (
	"hostctl/internal/secrets"
	"hostctl/internal/secrets/linuxstore"
)

func defaultSecretsAdapter() secrets.Adapter { return linuxstore.New() }
