package main

import (
	"os"

	"github.com/Git-on-my-level/hostctl/internal/app"
)

func main() {
	a := app.New()
	a.Progress = os.Stderr
	os.Exit(a.Main(os.Args[1:], os.Stdout, os.Stderr))
}
