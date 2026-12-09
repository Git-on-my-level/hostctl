//go:build linux

package changestamp

import (
	"io/fs"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Linux stamps file times from the coarse real-time clock (truncated to the
// filesystem's granule), and multigrain kernels never stamp a change below
// it. Reading that same clock makes the racy comparison exact instead of
// assuming how far it trails the wall clock: any change after the reading is
// stamped at or after it. A 1ns floor keeps the comparison strict.
const minGranule = time.Nanosecond

// pollStep is the coarse clock's own resolution (the kernel tick), measured
// rather than assumed: kernels are built with HZ 100, 250, 300 or 1000. If the
// kernel will not answer, 10ms is the slowest standard tick.
var pollStep = func() time.Duration {
	var res unix.Timespec
	if err := unix.ClockGetres(unix.CLOCK_REALTIME_COARSE, &res); err != nil || res.Nano() <= 0 {
		return 10 * time.Millisecond
	}
	return time.Duration(res.Nano())
}()

// StampNow reads the clock Linux stamps file times from.
func StampNow() (time.Time, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_REALTIME_COARSE, &now); err != nil {
		return time.Time{}, err
	}
	return time.Unix(now.Unix()), nil
}

// ChangeTime returns info's status-change time, or the zero time when the
// platform did not report one.
func ChangeTime(info fs.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec)
}
