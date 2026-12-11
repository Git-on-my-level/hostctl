//go:build !darwin && !linux

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/packages"
	"github.com/Git-on-my-level/hostctl/internal/packages/dpkg"
)

func defaultPackagesAdapter() packages.Adapter { return dpkg.New() }
