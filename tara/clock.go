package tara

import "time"

// Clock is the source of time. Everything that waits or compares times takes
// one, so that tests can move time by hand.
type Clock interface {
	Now() time.Time
	// After returns a channel that receives once d has passed. d <= 0 fires at once.
	After(d time.Duration) <-chan time.Time
}

// RealClock is the production clock. Now returns time.Now().Round(0):
// wall-clock time without the monotonic reading, so that differences show a
// suspend.
type RealClock struct{}

func (RealClock) Now() time.Time {
	return time.Now().Round(0)
}

func (RealClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}
