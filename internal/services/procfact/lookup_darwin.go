//go:build darwin

package procfact

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

func Available() bool {
	info, err := os.Stat("/bin/ps")
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func Lookup(pid int) (Fact, error) {
	alive, err := signalAlive(pid)
	if err != nil || !alive {
		return Fact{Alive: alive}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// TZ=UTC is part of the observation, not an inherited caller setting.
	// ps formats lstart in its own zone, and the environment passed here
	// replaces the caller's environment. Parsing that text as time.Local
	// follows the caller's TZ and shifts the kernel start by the system offset.
	output, err := boundedexec.RunWithOutputLimit(ctx, "", []string{"LC_ALL=C", "LANG=C", "TZ=UTC"}, 2*time.Second, 512, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "state=,lstart=")
	if err != nil {
		still, sigErr := signalAlive(pid)
		if sigErr == nil && !still {
			return Fact{Alive: false}, nil
		}
		return Fact{}, err
	}
	return parseDarwinPS(string(output))
}

func parseDarwinPS(output string) (Fact, error) {
	fields := strings.Fields(output)
	if len(fields) != 6 {
		return Fact{}, errShortPS
	}
	state := fields[0]
	if strings.HasPrefix(state, "Z") {
		return Fact{Alive: false}, nil
	}
	started, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(fields[1:6], " "), time.UTC)
	if err != nil {
		return Fact{Alive: true}, err
	}
	return Fact{Alive: true, StartedAt: started, StartKnown: true}, nil
}

var errShortPS = errPS("ps did not return state and start time")

type errPS string

func (e errPS) Error() string { return string(e) }
