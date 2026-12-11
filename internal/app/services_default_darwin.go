//go:build darwin

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/services"
	"github.com/Git-on-my-level/hostctl/internal/services/launchd"
)

func defaultServicesAdapter() services.Adapter { return launchd.New() }
