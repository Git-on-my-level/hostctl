//go:build !darwin && !linux

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
)

func defaultSecretsAdapter() secrets.Adapter { return linuxstore.New() }
