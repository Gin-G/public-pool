// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package durations reads and shows the lengths of time people set for
// session timeouts (ADR-0033), the same way in the hub's console, its chart
// and a site's chart: a Go duration ("90m", "2h"), a number of days ("7d"),
// or "0" for no limit.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package durations

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ErrSyntax: not a length of time. Its message is fit to show to people.
var ErrSyntax = errors.New("use a length of time such as 90m, 2h or 7d, or 0 for no limit")

// Parse reads v: "" is not set (nil); "0", "none" or "never" is no limit
// (0); otherwise a Go duration or a number of days.
func Parse(v string) (*time.Duration, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "":
		return nil, nil
	case "0", "none", "never":
		d := time.Duration(0)
		return &d, nil
	}
	if n, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 0 || days > 100000 {
			return nil, fmt.Errorf("%q: %w", v, ErrSyntax)
		}
		d := time.Duration(days) * 24 * time.Hour
		return &d, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return nil, fmt.Errorf("%q: %w", v, ErrSyntax)
	}
	return &d, nil
}

// Or0 is Parse with "not set" as 0.
func Or0(v string) (time.Duration, error) {
	d, err := Parse(v)
	if err != nil || d == nil {
		return 0, err
	}
	return *d, nil
}

// Format shows a timeout: "no limit", or e.g. "2h", "90m", "7d".
func Format(d time.Duration) string {
	switch {
	case d <= 0:
		return "no limit"
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// Shorter is the stricter of two timeouts where 0 means no limit.
func Shorter(a, b time.Duration) time.Duration {
	switch {
	case a <= 0:
		return max(b, 0)
	case b <= 0:
		return a
	}
	return min(a, b)
}
