// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"fmt"
	"slices"
	"time"

	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool-src/engine/config"
)

// Severity decides what a failed check does (install/docs/preflight.md "Checks").
type Severity string

const (
	// Blocking: the site is NotReady and `join` refuses to enroll.
	Blocking Severity = "Blocking"
	// Gating: only the capabilities listed in Gates are withheld.
	Gating Severity = "Gating"
	// Warning: reported, gates nothing.
	Warning Severity = "Warning"
)

// Status is the result of one check.
type Status string

const (
	StatusPass Status = "Pass"
	StatusFail Status = "Fail"
	// StatusSkipped: not run because the admin skipped it or a dependency did
	// not pass. Counts as failed for gating and for dependents.
	StatusSkipped Status = "Skipped"
	// StatusNotApplicable: the check does not apply to this configuration
	// (e.g. IngressClass in hubTunnel mode). Neutral.
	StatusNotApplicable Status = "NotApplicable"
)

// Outcome is what a check's Run function returns.
type Outcome struct {
	Status Status
	// Reason is a stable CamelCase code. It is sent to the hub and feeds pilot
	// metrics, so it must never contain paths, hostnames, or UIDs.
	Reason string
	// Message is for the site admin only and never leaves the site.
	Message string
}

func Pass(reason, format string, a ...any) Outcome {
	return Outcome{StatusPass, reason, fmt.Sprintf(format, a...)}
}

func Fail(reason, format string, a ...any) Outcome {
	return Outcome{StatusFail, reason, fmt.Sprintf(format, a...)}
}

func NotApplicable(format string, a ...any) Outcome {
	return Outcome{StatusNotApplicable, "NotApplicable", fmt.Sprintf(format, a...)}
}

// Check is one preflight check with a stable ID.
type Check struct {
	ID       string
	Severity Severity
	// Gates lists what a failure withholds (shown to admins; drives advertising later).
	Gates []string
	// DependsOn lists checks that must pass first. They must be registered earlier.
	DependsOn []string
	Run       func(ctx context.Context, env *Env) Outcome
}

// Env is what checks may use. Checks create test resources only in the
// scratch namespace (see scratch.go).
type Env struct {
	Kube          kubernetes.Interface
	APIExtensions apiextclient.Interface
	Values        config.Values
	// SystemNamespace is where the agent runs and site config lives.
	SystemNamespace string
	// TestImage runs test pods; needs sh, wget, httpd (busybox).
	TestImage         string
	KeepTestResources bool
	// SessionClusterRole is the ClusterRole the agent binds inside each session
	// namespace it creates (rendered by the chart). Empty in plain CLI mode:
	// then no binding is made and least privilege is not verified.
	SessionClusterRole string

	scratch *scratch
}

// Registry holds checks in registration order.
type Registry struct {
	checks []Check
	byID   map[string]int
}

func NewRegistry() *Registry { return &Registry{byID: map[string]int{}} }

// Register adds a check. Dependencies must already be registered, which
// keeps the graph acyclic and the run order obvious.
func (r *Registry) Register(c Check) error {
	switch {
	case c.ID == "":
		return fmt.Errorf("preflight: check with empty ID")
	case c.Run == nil:
		return fmt.Errorf("preflight: %s has no Run function", c.ID)
	case c.Severity != Blocking && c.Severity != Gating && c.Severity != Warning:
		return fmt.Errorf("preflight: %s has invalid severity %q", c.ID, c.Severity)
	}
	if _, dup := r.byID[c.ID]; dup {
		return fmt.Errorf("preflight: duplicate check ID %s", c.ID)
	}
	for _, d := range c.DependsOn {
		if _, ok := r.byID[d]; !ok {
			return fmt.Errorf("preflight: %s depends on %s, which is not registered (register it first)", c.ID, d)
		}
	}
	r.byID[c.ID] = len(r.checks)
	r.checks = append(r.checks, c)
	return nil
}

// MustRegister panics on a programming error in check wiring.
func (r *Registry) MustRegister(cs ...Check) {
	for _, c := range cs {
		if err := r.Register(c); err != nil {
			panic(err)
		}
	}
}

// IDs returns every registered check ID in order.
func (r *Registry) IDs() []string {
	ids := make([]string, len(r.checks))
	for i, c := range r.checks {
		ids[i] = c.ID
	}
	return ids
}

// Options control a run.
type Options struct {
	// Only, if set, runs just these checks plus whatever they depend on.
	Only []string
	// Skip marks checks Skipped without running them.
	Skip []string
	// Timeout per check. Zero means 2 minutes.
	Timeout time.Duration
}

// Run executes the selected checks in order and always cleans up test
// resources (unless env.KeepTestResources).
func Run(ctx context.Context, r *Registry, env *Env, opts Options) (*Report, error) {
	selected, err := r.selection(opts.Only)
	if err != nil {
		return nil, err
	}
	for _, id := range opts.Skip {
		if _, ok := r.byID[id]; !ok {
			return nil, fmt.Errorf("preflight: unknown check %q in skip list", id)
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}

	rep := &Report{StartedAt: time.Now().UTC()}
	status := map[string]Status{}
	defer func() {
		// Cleanup gets its own context so a cancelled run still cleans up.
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if cerr := env.cleanup(cctx); cerr != nil {
			rep.CleanupError = cerr.Error()
		}
	}()

	for _, c := range r.checks {
		if !selected[c.ID] {
			continue
		}
		res := Result{ID: c.ID, Severity: c.Severity, Gates: c.Gates}
		switch {
		case slices.Contains(opts.Skip, c.ID):
			res.Outcome = Outcome{StatusSkipped, "SkippedByAdmin", "listed in preflight.skip"}
		case blockedBy(c, status) != "":
			res.Outcome = Outcome{StatusSkipped, "DependencyNotPassed", "depends on " + blockedBy(c, status)}
		default:
			start := time.Now()
			res.Outcome = runOne(ctx, c, env, timeout)
			res.Duration = time.Since(start).Round(time.Millisecond)
		}
		status[c.ID] = res.Status
		rep.Results = append(rep.Results, res)
	}
	return rep, nil
}

// blockedBy returns the first dependency that did not pass (NotApplicable counts as passing).
func blockedBy(c Check, status map[string]Status) string {
	for _, d := range c.DependsOn {
		if s := status[d]; s != StatusPass && s != StatusNotApplicable {
			return d
		}
	}
	return ""
}

func runOne(ctx context.Context, c Check, env *Env, timeout time.Duration) (out Outcome) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			out = Fail("CheckPanicked", "internal error: %v", p)
		}
	}()
	out = c.Run(cctx, env)
	if out.Status == "" {
		out = Fail("CheckReturnedNothing", "internal error: check returned no status")
	}
	if cctx.Err() != nil && out.Status == StatusFail && out.Reason == "" {
		out.Reason = "TimedOut"
	}
	return out
}

// selection returns the set of checks to run: all, or Only plus their dependencies.
func (r *Registry) selection(only []string) (map[string]bool, error) {
	sel := map[string]bool{}
	if len(only) == 0 {
		for _, c := range r.checks {
			sel[c.ID] = true
		}
		return sel, nil
	}
	var add func(id string) error
	add = func(id string) error {
		i, ok := r.byID[id]
		if !ok {
			return fmt.Errorf("preflight: unknown check %q (known: %v)", id, r.IDs())
		}
		if sel[id] {
			return nil
		}
		sel[id] = true
		for _, d := range r.checks[i].DependsOn {
			if err := add(d); err != nil {
				return err
			}
		}
		return nil
	}
	for _, id := range only {
		if err := add(id); err != nil {
			return nil, err
		}
	}
	return sel, nil
}
