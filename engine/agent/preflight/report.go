// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// Result is one check's outcome in a report.
type Result struct {
	ID       string
	Severity Severity
	Gates    []string
	Outcome
	Duration time.Duration
}

// Phase is the site phase derived from a report (install/docs/preflight.md "Results in SiteOffer").
type Phase string

const (
	PhaseReady    Phase = "Ready"
	PhaseDegraded Phase = "Degraded"
	PhaseNotReady Phase = "NotReady"
)

// Report is the outcome of one preflight run.
type Report struct {
	StartedAt    time.Time
	Results      []Result
	CleanupError string
}

func failed(s Status) bool { return s == StatusFail || s == StatusSkipped }

// Phase: NotReady if any blocking check did not pass, Degraded if any gating
// check did not pass, else Ready. Warnings never change the phase.
func (r *Report) Phase() Phase {
	p := PhaseReady
	for _, res := range r.Results {
		if !failed(res.Status) {
			continue
		}
		switch res.Severity {
		case Blocking:
			return PhaseNotReady
		case Gating:
			p = PhaseDegraded
		}
	}
	return p
}

// ExitCode: 1 if a blocking check did not pass (the CLI contract in install/docs/preflight.md), else 0.
func (r *Report) ExitCode() int {
	if r.Phase() == PhaseNotReady {
		return 1
	}
	return 0
}

// Condition mirrors one entry of SiteOffer status.preflight.conditions.
type Condition struct {
	Type     string `json:"type"`
	Status   string `json:"status"`
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
	Message  string `json:"message,omitempty"`
}

// Conditions converts results to SiteOffer-style conditions. Messages are
// included here (site-local); the hub only ever receives type and reason.
func (r *Report) Conditions() []Condition {
	out := make([]Condition, 0, len(r.Results))
	for _, res := range r.Results {
		st := "True"
		if failed(res.Status) {
			st = "False"
		}
		out = append(out, Condition{res.ID, st, string(res.Severity), res.Reason, res.Message})
	}
	return out
}

type jsonReport struct {
	LastRun      time.Time   `json:"lastRun"`
	Phase        Phase       `json:"phase"`
	Conditions   []Condition `json:"conditions"`
	CleanupError string      `json:"cleanupError,omitempty"`
}

func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(jsonReport{r.StartedAt, r.Phase(), r.Conditions(), r.CleanupError})
}

func (r *Report) WriteText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tSEVERITY\tRESULT\tREASON\tTIME\tDETAIL")
	counts := map[Status]int{}
	for _, res := range r.Results {
		counts[res.Status]++
		d := "-"
		if res.Duration > 0 {
			d = res.Duration.Round(100 * time.Millisecond).String()
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", res.ID, res.Severity, res.Status, res.Reason, d, oneLine(res.Message))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nphase: %s  (%d passed, %d failed, %d skipped, %d not applicable)\n",
		r.Phase(), counts[StatusPass], counts[StatusFail], counts[StatusSkipped], counts[StatusNotApplicable])
	for _, res := range r.Results {
		if failed(res.Status) && len(res.Gates) > 0 {
			fmt.Fprintf(w, "  %s withholds: %s\n", res.ID, strings.Join(res.Gates, ", "))
		}
	}
	if r.CleanupError != "" {
		fmt.Fprintf(w, "WARNING: cleanup failed: %s\n", r.CleanupError)
	}
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
