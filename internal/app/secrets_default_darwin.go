//go:build darwin

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	"github.com/Git-on-my-level/hostctl/internal/secrets/darwinstore"
)

func defaultSecretsAdapter() secrets.Adapter { return darwinstore.New() }
