package tara

import "time"

const (
	RefreshMargin   = 5 * time.Minute  // refresh this long before expiry
	RefreshReserve  = 60 * time.Second // operations must end this long before expiry
	MinOpBudget     = 10 * time.Second // do not start an operation with less time than this
	SwitchTimeout   = 15 * time.Second // one identity switch, detached from the caller
	RequestTimeout  = 30 * time.Second // one HTTP request to a portal
	RetryMin        = 5 * time.Second  // first retry delay for refresh and recovery
	RetryMax        = 60 * time.Second // retry delay doubles up to this
	TimeJump        = 2 * time.Minute  // a wait that overshoots by more than this is a time jump
	UnsettledWindow = 10 * time.Minute // how long a session stays flagged after an ambiguous switch
	QueueSize       = 16               // waiting agent operations per service
	LoginTimeout    = 5 * time.Minute  // one login attempt
	LoginPoll       = 1 * time.Second
	MaxLoginHops    = 20
	ResultLimit     = 64 * 1024 // bytes of JSON an agent may receive from one call
	ShutdownGrace   = 20 * time.Second
)
