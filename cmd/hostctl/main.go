package main

import (
	"fmt"
	"os"

	"hostctl/internal/app"
	"hostctl/internal/contract"
)

func main() {
	a := app.New()
	request, err := a.Parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(contract.ExitUsage)
	}
	envelope, exit := a.Run(request)
	var data []byte
	if request.Output == "text" {
		data, err = contract.MarshalText(envelope)
	} else {
		data, err = contract.Marshal(envelope)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "encode response:", err)
		os.Exit(contract.ExitOperational)
	}
	if request.Output == "text" {
		_, _ = os.Stdout.Write(data)
	} else {
		_, _ = os.Stdout.Write(append(data, '\n'))
	}
	os.Exit(exit)
}
