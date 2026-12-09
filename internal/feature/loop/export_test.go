package loop

import "time"

// SetTimingForTest overrides trust polling and idle grace durations for tests and returns a restore func.
func SetTimingForTest(trustOut, trustPoll, idle time.Duration) func() {
	prevTrustOut, prevTrustPoll, prevIdle := trustTimeout, trustInterval, idleGrace
	trustTimeout = trustOut
	trustInterval = trustPoll
	idleGrace = idle
	return func() {
		trustTimeout = prevTrustOut
		trustInterval = prevTrustPoll
		idleGrace = prevIdle
	}
}
