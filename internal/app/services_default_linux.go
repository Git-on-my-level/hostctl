//go:build linux

package app

import (
	"hostctl/internal/services"
	"hostctl/internal/services/systemd"
)

func defaultServicesAdapter() services.Adapter { return systemd.New() }
