package eval

import (
	"context"
	"time"
)

type observationClockKey struct{}

// WithObservationClock supplies the time at which external evidence is read.
// Policy age still uses the run's frozen timestamp. Sharing this clock across
// queued classes prevents fresh publications from looking future-dated.
func WithObservationClock(ctx context.Context, clock func() time.Time) context.Context {
	return context.WithValue(ctx, observationClockKey{}, clock)
}

// ObservationTime uses the observation clock, or the caller's advancing clock.
func ObservationTime(ctx context.Context, fallback time.Time) time.Time {
	if clock, ok := ctx.Value(observationClockKey{}).(func() time.Time); ok {
		return clock()
	}
	return fallback
}
