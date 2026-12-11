// reclaim-snapshot exposes only the content binding needed by the disposable
// native acceptance driver. It does not publish or attest any admission.
package main

import (
	"context"
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	e, err := judgment.Snapshot(context.Background(), os.Args[1])
	result := map[string]any{"ok": err == nil, "state_digest": e.StateDigest}
	if err != nil {
		result["problem"] = err.Error()
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil {
		os.Exit(2)
	}
}
