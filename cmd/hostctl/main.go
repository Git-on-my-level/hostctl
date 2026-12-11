package main

import (
	"fmt"
	"os"

	"github.com/Git-on-my-level/hostctl/internal/app"
	"github.com/Git-on-my-level/hostctl/internal/contract"
)

func main() {
	a := app.New()
	a.Progress = os.Stderr
	request, err := a.Parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(contract.ExitUsage)
	}
	envelope, exit := a.Run(request)
	expiryRetries := 0
	for request.Command == "storage.auto" {
		progress := app.ContinueStorageAuto(envelope, exit)
		expired := expiryRetries == 0 && app.RetryExpiredStorageAuto(envelope, exit)
		if !progress && !expired {
			break
		}
		if expired {
			expiryRetries++
		}
		// Every tick has already durably completed its maintenance receipt.
		// Preserve each intermediate envelope in the supervisor error log;
		// stdout remains the final single command envelope.
		tick, encodeErr := contract.Marshal(envelope)
		if encodeErr != nil {
			fmt.Fprintln(os.Stderr, "encode pressure tick:", encodeErr)
			os.Exit(contract.ExitOperational)
		}
		fmt.Fprintln(os.Stderr, string(tick))
		envelope, exit = a.Run(request)
	}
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
