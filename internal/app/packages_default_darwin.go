//go:build darwin

package app

import (
	"hostctl/internal/packages"
	"hostctl/internal/packages/homebrew"
)

func defaultPackagesAdapter() packages.Adapter { return homebrew.New() }
