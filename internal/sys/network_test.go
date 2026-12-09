package sys

import (
	"strings"
	"testing"
	"time"
)

func TestNetworkCeiling(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == NetworkTimeoutEnv {
				return value
			}
			return ""
		}
	}

	cases := []struct {
		name    string
		getenv  func(string) string
		kind    NetworkKind
		want    time.Duration
		wantErr string
	}{
		{
			name: "a request gets the request ceiling",
			kind: NetworkRequest,
			want: NetworkRequestTimeout,
		},
		{
			name: "a transfer gets the transfer ceiling",
			kind: NetworkTransfer,
			want: NetworkTransferTimeout,
		},
		{
			name:   "an unset variable keeps the default",
			getenv: env(""),
			kind:   NetworkRequest,
			want:   NetworkRequestTimeout,
		},
		{
			name:   "one value overrides both kinds",
			getenv: env(" 45s "),
			kind:   NetworkTransfer,
			want:   45 * time.Second,
		},
		{
			name:   "zero leaves network commands unbounded",
			getenv: env("0"),
			kind:   NetworkRequest,
			want:   0,
		},
		{
			name:    "a duration in prose is refused rather than defaulted",
			getenv:  env("2 minutes"),
			kind:    NetworkRequest,
			wantErr: `UTA_NET_TIMEOUT: "2 minutes" is not a duration`,
		},
		{
			name:    "a negative duration is refused",
			getenv:  env("-5m"),
			kind:    NetworkRequest,
			wantErr: "is not a duration",
		},
		{
			name:   "no environment seam at all still resolves",
			getenv: nil,
			kind:   NetworkTransfer,
			want:   NetworkTransferTimeout,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NetworkCeiling(tc.getenv, tc.kind)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ceiling = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNetworkCeilingIsGenerous(t *testing.T) {
	// A ceiling is a stall detector, not a budget: both must leave a slow home
	// link room for real work, or the fix becomes the failure.
	if NetworkRequestTimeout < time.Minute {
		t.Fatalf("request ceiling %s is short enough to kill a slow link", NetworkRequestTimeout)
	}
	if NetworkTransferTimeout <= NetworkRequestTimeout {
		t.Fatalf("transfer ceiling %s must exceed request ceiling %s", NetworkTransferTimeout, NetworkRequestTimeout)
	}
}
