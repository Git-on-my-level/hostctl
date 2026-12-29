package app

import (
	"io"
	"os"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// Main runs one argv and returns the process exit code. Stdout carries only a
// successful result. Every nonzero exit leaves stdout empty and ends stderr with
// one JSON error line, or with the complete envelope under --verbose.
func (a *App) Main(args []string, stdout, stderr io.Writer) int {
	request, err := a.Parse(args)
	if err != nil {
		writeLine(stderr, contract.ErrorLine{Code: "usage_error", Message: err.Error(), Next: usageNext(args)}.Marshal())
		return contract.ExitUsage
	}
	if request.Command == "help" && request.Output == "text" {
		if text, ok := HelpText(request); ok {
			_, _ = io.WriteString(stdout, text)
			return contract.ExitOK
		}
	}
	// One budget covers config resolution, lock waits and every continuation.
	if request.Command == "storage.auto" {
		deadline := storageAutoDeadline(3 * time.Hour)
		defer deadline.Stop()
	}
	envelope, exit := a.Run(request)
	expiryRetries := 0
	for request.Command == "storage.auto" {
		progress := ContinueStorageAuto(envelope, exit)
		expired := expiryRetries == 0 && RetryExpiredStorageAuto(envelope, exit)
		if !progress && !expired {
			break
		}
		if expired {
			expiryRetries++
		}
		// Every tick has already durably completed its maintenance receipt.
		// Preserve each intermediate envelope in the supervisor error log;
		// stdout remains the final single command envelope.
		tick, err := contract.Marshal(envelope)
		if err != nil {
			return encodeFailure(stderr, envelope, err)
		}
		writeLine(stderr, tick)
		envelope, exit = a.Run(request)
	}
	// A failure never writes to stdout. The result it leaves behind, such as
	// doctor findings or a partial apply, goes to stderr ahead of the error line.
	document := stdout
	if exit != contract.ExitOK {
		document = stderr
	}
	if exit == contract.ExitOK || envelope.Result != nil || request.Verbose {
		encode := contract.MarshalCompact
		switch {
		case request.Output == "text":
			encode = contract.MarshalText
		case request.Verbose:
			encode = contract.Marshal
		}
		data, err := encode(envelope)
		if err != nil {
			return encodeFailure(stderr, envelope, err)
		}
		if request.Output == "text" {
			_, _ = document.Write(data)
		} else {
			writeLine(document, data)
		}
	}
	// With --verbose the envelope already carries the whole error, so stderr
	// stays one document.
	if exit != contract.ExitOK && (!request.Verbose || request.Output == "text") {
		writeLine(stderr, contract.ErrorLineFor(envelope, exit).Marshal())
	}
	return exit
}

func writeLine(out io.Writer, data []byte) {
	_, _ = out.Write(append(data, '\n'))
}

// encodeFailure reports a result that exists but could not be printed. The
// command itself has already run.
func encodeFailure(stderr io.Writer, envelope contract.Envelope, err error) int {
	envelope.Errors, envelope.NextActions = nil, nil
	exit := envelope.Fail(contract.ExitOperational, "output_encode_failed", "the command ran but its output could not be encoded", map[string]any{"error": err.Error()})
	writeLine(stderr, contract.ErrorLineFor(envelope, exit).Marshal())
	return exit
}

// A stalled filesystem call may never observe context cancellation. Exit the
// process so the kernel releases the flock. Never race the mutator by closing
// its lock or writing a completion from the timer goroutine. The next Begin
// accounts for the interrupted run under that same lock.
func storageAutoDeadline(limit time.Duration) *time.Timer {
	return time.AfterFunc(limit, func() {
		// Even the supervisor log may be on a stalled filesystem.
		time.AfterFunc(time.Second, func() { os.Exit(contract.ExitPartial) })
		writeLine(os.Stderr, contract.ErrorLine{
			Code:      "storage_auto_deadline",
			Message:   "storage auto interrupted at the " + limit.String() + " wall limit, mutations may be incomplete",
			WriteSent: true,
			Next:      "hostctl explain --code storage_auto_deadline",
		}.Marshal())
		os.Exit(contract.ExitPartial)
	})
}
