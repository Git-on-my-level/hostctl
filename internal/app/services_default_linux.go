//go:build linux

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/services"
	"github.com/Git-on-my-level/hostctl/internal/services/systemd"
)

func defaultServicesAdapter() services.Adapter { return systemd.New() }
