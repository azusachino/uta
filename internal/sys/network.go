package sys

import (
	"fmt"
	"strings"
	"time"
)

// Network ceilings. A command that waits on another machine can stall with no
// output at all — a dropped ssh handshake, a DNS hole, a credential prompt — and
// one stalled call holds whatever run owns it. These are stall detectors, not
// performance budgets: each is generous for the work its kind does.
const (
	// NetworkRequestTimeout bounds one fetch-like request: what a pull moved, or
	// one API call.
	NetworkRequestTimeout = 2 * time.Minute

	// NetworkTransferTimeout bounds one command that carries repository data or a
	// chain of requests: a clone, or a push.
	NetworkTransferTimeout = 10 * time.Minute

	// NetworkTimeoutEnv overrides both ceilings with a Go duration ("90s", "20m").
	// "0" leaves network commands unbounded. The name is uta's, so it reads as
	// this toolset's own policy rather than a command's setting.
	NetworkTimeoutEnv = "UTA_NET_TIMEOUT"
)

// NetworkKind is what one network command carries, which sets its ceiling.
type NetworkKind int

const (
	// NetworkRequest is one request, or what one pull moved.
	NetworkRequest NetworkKind = iota

	// NetworkTransfer is a whole repository, or a chain of requests.
	NetworkTransfer
)

// NetworkCeiling resolves the ceiling for one network command. getenv is the
// caller's own environment seam (cli.Env.Getenv, or os.Getenv in a daemon), so a
// test pins the value without touching the process environment.
//
// A malformed value is an error rather than a silent return to the default: a
// typo must not read as "timeouts are off".
func NetworkCeiling(getenv func(string) string, kind NetworkKind) (time.Duration, error) {
	ceiling := NetworkRequestTimeout
	if kind == NetworkTransfer {
		ceiling = NetworkTransferTimeout
	}
	if getenv == nil {
		return ceiling, nil
	}
	raw := strings.TrimSpace(getenv(NetworkTimeoutEnv))
	if raw == "" {
		return ceiling, nil
	}
	override, err := time.ParseDuration(raw)
	if err != nil || override < 0 {
		return 0, fmt.Errorf("%s: %q is not a duration like 90s, 20m or 0", NetworkTimeoutEnv, raw)
	}
	return override, nil
}
