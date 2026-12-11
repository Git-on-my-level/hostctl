//go:build darwin

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/packages"
	"github.com/Git-on-my-level/hostctl/internal/packages/homebrew"
)

func defaultPackagesAdapter() packages.Adapter { return homebrew.New() }
