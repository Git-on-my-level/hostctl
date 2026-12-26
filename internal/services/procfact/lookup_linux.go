//go:build linux

package procfact

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

func Available() bool {
	info, err := os.Stat("/proc/self")
	return err == nil && info.IsDir()
}

func Lookup(pid int) (Fact, error) {
	alive, err := signalAlive(pid)
	if err != nil || !alive {
		return Fact{Alive: alive}, err
	}
	data, err := readBounded("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return Fact{Alive: false}, nil
		}
		return Fact{}, err
	}
	state, ticks, err := parseProcStat(string(data))
	if err != nil {
		return Fact{}, err
	}
	if strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
		return Fact{Alive: false}, nil
	}
	boot, err := bootTime()
	if err != nil {
		return Fact{Alive: true}, err
	}
	hz, err := clockTicks()
	if err != nil {
		return Fact{Alive: true}, err
	}
	if hz <= 0 {
		return Fact{Alive: true}, errors.New("CLK_TCK is non-positive")
	}
	return Fact{Alive: true, StartedAt: startUnix(boot, ticks, hz), StartKnown: true}, nil
}

func startUnix(boot time.Time, ticks, hz int64) time.Time {
	// Split whole seconds and fractional ticks so ticks*1e9 cannot overflow int64
	// on high-uptime hosts (overflows at ~106 days with HZ=1000, ~2.9y with HZ=100).
	sec := ticks / hz
	rem := ticks % hz
	ns := (rem * int64(time.Second)) / hz
	return time.Unix(boot.Unix()+sec, int64(boot.Nanosecond())+ns).UTC()
}

func parseProcStat(data string) (string, int64, error) {
	end := strings.LastIndex(data, ")")
	if end < 0 || end+2 >= len(data) || data[end+1] != ' ' {
		return "", 0, errors.New("proc stat has no command field")
	}
	fields := strings.Fields(data[end+2:])
	// Field 3 is state. Field 22 is starttime, so index 19 of the post-command fields.
	if len(fields) < 20 {
		return "", 0, errors.New("proc stat omitted starttime")
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks < 0 {
		return "", 0, errors.New("proc stat starttime is invalid")
	}
	return fields[0], ticks, nil
}

func bootTime() (time.Time, error) {
	file, err := os.Open("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	defer file.Close()
	return parseBootTime(io.LimitReader(file, 4<<20))
}

func parseBootTime(r io.Reader) (time.Time, error) {
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, "btime ") {
			seconds, convErr := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
			if convErr != nil || seconds <= 0 {
				return time.Time{}, errors.New("proc stat btime is invalid")
			}
			return time.Unix(seconds, 0).UTC(), nil
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return time.Time{}, err
		}
	}
	return time.Time{}, errors.New("proc stat omitted btime")
}

var (
	hzMu  sync.Mutex
	hzVal int64
)

func clockTicks() (int64, error) {
	hzMu.Lock()
	defer hzMu.Unlock()
	if hzVal > 0 {
		return hzVal, nil
	}
	var lastErr error
	for _, path := range []string{"/usr/bin/getconf", "/bin/getconf"} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		output, runErr := boundedexec.RunWithOutputLimit(ctx, "", []string{"LC_ALL=C"}, 2*time.Second, 64, path, "CLK_TCK")
		cancel()
		if runErr != nil {
			lastErr = runErr
			continue
		}
		val, parseErr := strconv.ParseInt(strings.TrimSpace(string(output)), 10, 64)
		if parseErr != nil || val <= 0 {
			lastErr = errors.New("CLK_TCK is invalid")
			continue
		}
		hzVal = val
		return hzVal, nil
	}
	if lastErr != nil {
		return 0, lastErr
	}
	return 0, errors.New("CLK_TCK is unavailable")
}

func readBounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<16+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1<<16 {
		return nil, errors.New(path + " exceeded the bounded read")
	}
	return data, nil
}
