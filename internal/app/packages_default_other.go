//go:build !darwin && !linux

package app

import (
	"hostctl/internal/packages"
	"hostctl/internal/packages/dpkg"
)

func defaultPackagesAdapter() packages.Adapter { return dpkg.New() }
