//go:build darwin

package app

import (
	"hostctl/internal/services"
	"hostctl/internal/services/launchd"
)

func defaultServicesAdapter() services.Adapter { return launchd.New() }
