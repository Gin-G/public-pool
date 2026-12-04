// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package durations

import (
	"testing"
	"time"
)

func TestParseFormat(t *testing.T) {
	for in, want := range map[string]time.Duration{"0": 0, "none": 0, "90m": 90 * time.Minute, "2h": 2 * time.Hour, "7d": 7 * 24 * time.Hour, " 1h30m ": 90 * time.Minute} {
		d, err := Parse(in)
		if err != nil || d == nil || *d != want {
			t.Errorf("%q: %v %v", in, d, err)
		}
	}
	if d, err := Parse(""); d != nil || err != nil {
		t.Error("empty is not set")
	}
	for _, bad := range []string{"two hours", "-1h", "1x", "-3d", "d"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for d, want := range map[time.Duration]string{0: "no limit", 2 * time.Hour: "2h", 90 * time.Minute: "90m", 7 * 24 * time.Hour: "7d"} {
		if got := Format(d); got != want {
			t.Errorf("Format(%v) = %q", d, got)
		}
	}
	if Shorter(0, time.Hour) != time.Hour || Shorter(2*time.Hour, time.Hour) != time.Hour || Shorter(0, 0) != 0 || Shorter(time.Minute, 0) != time.Minute {
		t.Error("Shorter")
	}
}
