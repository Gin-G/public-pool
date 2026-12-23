// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/durations"
	productconfig "github.com/Gin-G/public-pool/product/config"
)

// MachineKind is the template kind of a machine (ADR-0041).
const MachineKind = "machine"

// machineSize names a machine's one size: what its site gave it.
const machineSize = "machine"

// machinePort is where a machine's screen is served (the chart's `screen`
// container: noVNC through websockify, templates/site/machines.yaml).
const machinePort = 6080

// machineTimeout: a machine's image is large (gigabytes), so its first start
// on a node takes longer than a session's.
const machineTimeout = 30 * time.Minute

// Machines are workloads the site's chart defines whole, privileges
// included, which the agent may only switch on and off (ADR-0041). It has no
// right to create or change one: only to scale the StatefulSets the chart
// names, and to write who is using each in its claim ConfigMap. One person
// uses a machine at a time; switching it off deletes its pod, and with it
// everything but the machine's shared storage.
type Machines struct {
	Kube      kubernetes.Interface
	Namespace string
	List      []productconfig.Machine
	Log       *slog.Logger
	// Poll and SettleTimeout are for tests (default 2s and 3m): how often to
	// look, and how long the last person's pod may take to go.
	Poll          time.Duration
	SettleTimeout time.Duration

	// mu: a claim and the switching that goes with it are one step. Only one
	// agent runs per site.
	mu sync.Mutex
}

// Claim keys: who is using a machine, in its claim ConfigMap.
const (
	claimRoute    = "route"
	claimOrder    = "workOrder"
	claimOwner    = "owner" // ownerID, never the subject
	claimSince    = "since"
	claimIdle     = "idleSeconds"
	claimLifetime = "maxLifetimeSeconds"
)

var errMachineBusy = errors.New("in use")

func (m *Machines) find(name string) (productconfig.Machine, bool) {
	if m == nil {
		return productconfig.Machine{}, false
	}
	for _, x := range m.List {
		if x.Name == name {
			return x, true
		}
	}
	return productconfig.Machine{}, false
}

// object is the name of a machine's StatefulSet, Service and claim.
func machineObject(name string) string { return "machine-" + name }

func (m *Machines) addr(name string) string {
	return fmt.Sprintf("%s.%s.svc:%d", machineObject(name), m.Namespace, machinePort)
}

// template is a machine as the site offers it.
func machineTemplate(x productconfig.Machine) SessionTemplate {
	return SessionTemplate{Name: x.Name, Kind: MachineKind, Image: x.Image, Title: x.Title, Description: x.Description,
		Size: &engineconfig.Flavor{Name: machineSize, CPU: x.Resources.CPU, Memory: x.Resources.Memory, GPU: x.GPU}}
}

func (m *Machines) claims() interface {
	Get(context.Context, string, metav1.GetOptions) (*corev1.ConfigMap, error)
	Update(context.Context, *corev1.ConfigMap, metav1.UpdateOptions) (*corev1.ConfigMap, error)
} {
	return m.Kube.CoreV1().ConfigMaps(m.Namespace)
}

func (m *Machines) scale(ctx context.Context, name string, replicas int32) error {
	sets := m.Kube.AppsV1().StatefulSets(m.Namespace)
	s, err := sets.GetScale(ctx, machineObject(name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if s.Spec.Replicas == replicas {
		return nil
	}
	_, err = sets.UpdateScale(ctx, machineObject(name), &autoscalingv1.Scale{ObjectMeta: s.ObjectMeta,
		Spec: autoscalingv1.ScaleSpec{Replicas: replicas}}, metav1.UpdateOptions{})
	return err
}

// claim takes the machine for an order, switched off so the last person's
// pod goes; errMachineBusy if someone has it. The ConfigMap's resource version
// makes a race lose instead of overwriting.
func (m *Machines) claim(ctx context.Context, name string, o api.WorkOrder, idle, life time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cm, err := m.claims().Get(ctx, machineObject(name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if r := cm.Data[claimRoute]; r != "" && r != o.RouteID {
		return errMachineBusy
	}
	if err := m.scale(ctx, name, 0); err != nil {
		return err
	}
	cm = cm.DeepCopy()
	cm.Data = map[string]string{
		claimRoute: o.RouteID, claimOrder: o.ID, claimOwner: ownerID(o.Owner),
		claimSince:    time.Now().UTC().Format(time.RFC3339),
		claimIdle:     strconv.FormatInt(int64(idle/time.Second), 10),
		claimLifetime: strconv.FormatInt(int64(life/time.Second), 10),
	}
	_, err = m.claims().Update(ctx, cm, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return errMachineBusy
	}
	return err
}

// switchOn starts the machine, if route still has it.
func (m *Machines) switchOn(ctx context.Context, name, route string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.held(ctx, name, route) {
		return errors.New("the session was stopped")
	}
	return m.scale(ctx, name, 1)
}

func (m *Machines) held(ctx context.Context, name, route string) bool {
	cm, err := m.claims().Get(ctx, machineObject(name), metav1.GetOptions{})
	return err == nil && cm.Data[claimRoute] == route
}

// release switches the machine off and frees it, if route has it. In that
// order: a machine whose claim is gone is one nobody is using.
func (m *Machines) release(ctx context.Context, name, route string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cm, err := m.claims().Get(ctx, machineObject(name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if cm.Data[claimRoute] != route {
		return nil
	}
	if err := m.scale(ctx, name, 0); err != nil {
		return err
	}
	cm = cm.DeepCopy()
	cm.Data = nil
	_, err = m.claims().Update(ctx, cm, metav1.UpdateOptions{})
	return err
}

// SwitchOffUnclaimed switches off every machine nobody has. The chart can't
// set the number of replicas (each upgrade, or Argo CD, would then end
// whoever's session), so Kubernetes starts a new machine once by itself.
func (m *Machines) SwitchOffUnclaimed(ctx context.Context) {
	if m == nil {
		return
	}
	for _, x := range m.List {
		if err := m.switchOffUnclaimed(ctx, x.Name); err != nil && ctx.Err() == nil && m.Log != nil {
			m.Log.Warn("couldn't switch off an unused machine", "machine", x.Name, "err", err)
		}
	}
}

func (m *Machines) switchOffUnclaimed(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cm, err := m.claims().Get(ctx, machineObject(name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if cm.Data[claimRoute] != "" {
		return nil
	}
	return m.scale(ctx, name, 0)
}

// Watch calls SwitchOffUnclaimed until ctx ends. It runs from the agent's
// start, so a site still waiting to join doesn't leave a machine running.
func (m *Machines) Watch(ctx context.Context) {
	if m == nil || len(m.List) == 0 {
		return
	}
	for {
		m.SwitchOffUnclaimed(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (m *Machines) poll() time.Duration {
	if m.Poll > 0 {
		return m.Poll
	}
	return 2 * time.Second
}

// waitGone waits until the machine has no pod: the next person must never
// land in the last one's.
func (m *Machines) waitGone(ctx context.Context, name string) error {
	limit := m.SettleTimeout
	if limit == 0 {
		limit = 3 * time.Minute
	}
	deadline := time.Now().Add(limit)
	for {
		_, err := m.Kube.CoreV1().Pods(m.Namespace).Get(ctx, machineObject(name)+"-0", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the machine is still shutting down from its last use; try again in a few minutes")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.poll()):
		}
	}
}

// unschedulableAfter: how long a machine may wait for a node before its
// launch fails saying so (another workload has the GPU, usually).
const unschedulableAfter = time.Minute

func (m *Machines) waitReady(ctx context.Context, name, route string, timeout time.Duration) api.WorkOrderStatus {
	start := time.Now()
	for time.Since(start) < timeout {
		if p, err := m.Kube.CoreV1().Pods(m.Namespace).Get(ctx, machineObject(name)+"-0", metav1.GetOptions{}); err == nil {
			ready, st := podState(p)
			if st.State != "" {
				return st
			}
			if !m.held(ctx, name, route) {
				return failed("Stopped", "the session was stopped before it was ready")
			}
			if ready {
				return api.WorkOrderStatus{}
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable && time.Since(start) > unschedulableAfter {
					return failed("NoCapacity", "the site has no room for this machine now: something else is using the GPU, CPU or memory it needs")
				}
			}
		}
		select {
		case <-ctx.Done():
			return failed("Cancelled", "the agent stopped")
		case <-time.After(m.poll()):
		}
	}
	return failed("StartTimeout", "the machine didn't become ready within %s", timeout)
}

// startMachine gives a person one of the site's machines. The site's checks
// that apply to every launch (preflight, the signed order, the identity map)
// have passed.
func (b *Backend) startMachine(ctx context.Context, o api.WorkOrder, p SessionPayload, x productconfig.Machine) api.WorkOrderStatus {
	m := b.Machines
	idle, life, err := b.sessionTimeouts(p)
	if err != nil {
		return failed("TimeoutsInvalid", "%v", err)
	}
	if err := m.claim(ctx, x.Name, o, idle, life); errors.Is(err, errMachineBusy) {
		return failed("MachineBusy", "someone else is using %s now; it's free again when they stop their session", x.Title)
	} else if err != nil {
		return failed("MachineError", "claiming the machine: %v", err)
	}
	// Anything that fails from here gives the machine back. When the agent
	// itself is stopping, the claim stays for Reap, as a session's pod does.
	fail := func(st api.WorkOrderStatus) api.WorkOrderStatus {
		if ctx.Err() == nil {
			if err := m.release(ctx, x.Name, o.RouteID); err != nil && b.Log != nil {
				b.Log.Warn("couldn't free a machine that failed to start; it stays taken until it's reaped", "machine", x.Name, "err", err)
			}
		}
		return st
	}
	if err := m.waitGone(ctx, x.Name); err != nil {
		return fail(failed("MachineBusy", "%v", err))
	}
	if err := m.switchOn(ctx, x.Name, o.RouteID); err != nil {
		return fail(failed("MachineError", "starting the machine: %v", err))
	}
	timeout := b.StartTimeout
	if timeout == 0 {
		timeout = machineTimeout
	}
	if st := m.waitReady(ctx, x.Name, o.RouteID, timeout); st.State != "" {
		return fail(st)
	}
	b.mu.Lock()
	if b.routes == nil {
		b.routes = map[string]string{}
	}
	b.routes[o.RouteID] = m.addr(x.Name)
	b.mu.Unlock()
	return api.WorkOrderStatus{State: "running", Message: x.Title + " is ready", StripPrefix: true,
		Detail: detail(map[string]string{"template": x.Name, "interface": MachineKind, "image": x.Image, "flavor": machineSize})}
}

// resolve finds the machine a route has, after an agent restart.
func (m *Machines) resolve(ctx context.Context, route string) (string, bool) {
	if m == nil || route == "" {
		return "", false
	}
	for _, x := range m.List {
		if m.held(ctx, x.Name, route) {
			return m.addr(x.Name), true
		}
	}
	return "", false
}

// stopMachine frees the machine route has, if owner is who has it.
func (b *Backend) stopMachine(ctx context.Context, owner, route string) error {
	if b.Machines == nil {
		return nil
	}
	for _, x := range b.Machines.List {
		cm, err := b.Machines.claims().Get(ctx, machineObject(x.Name), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue // the chart hasn't made it (yet): nobody has it
		}
		if err != nil {
			return err
		}
		if cm.Data[claimRoute] == route && cm.Data[claimOwner] == ownerID(owner) {
			return b.Machines.release(ctx, x.Name, route)
		}
	}
	return nil
}

// reapMachines ends machine sessions past their idle timeout or longest run.
// Unlike a session pod, a machine has no deadline Kubernetes keeps: these end
// only while the agent runs.
func (b *Backend) reapMachines(ctx context.Context, now, started time.Time) ([]api.EndedSession, error) {
	if b.Machines == nil {
		return nil, nil
	}
	var out []api.EndedSession
	for _, x := range b.Machines.List {
		cm, err := b.Machines.claims().Get(ctx, machineObject(x.Name), metav1.GetOptions{})
		if err != nil {
			return out, fmt.Errorf("machine %s: %w", x.Name, err)
		}
		route := cm.Data[claimRoute]
		if route == "" {
			continue
		}
		since, err := time.Parse(time.RFC3339, cm.Data[claimSince])
		if err != nil {
			since = started
		}
		seconds := func(key string) time.Duration {
			n, _ := strconv.ParseInt(strings.TrimSpace(cm.Data[key]), 10, 64)
			return time.Duration(max(n, 0)) * time.Second
		}
		idle, life := seconds(claimIdle), seconds(claimLifetime)
		last := since
		if started.After(last) {
			last = started
		}
		b.mu.Lock()
		if t, ok := b.active[route]; ok && t.After(last) {
			last = t
		}
		b.mu.Unlock()
		var st api.WorkOrderStatus
		switch {
		case life > 0 && now.Sub(since) >= life:
			st = api.WorkOrderStatus{State: "stopped", Reason: "MaxLifetime", Message: "the session reached the longest it may run here (" + durations.Format(life) + ")"}
		case idle > 0 && now.Sub(last) >= idle:
			st = api.WorkOrderStatus{State: "stopped", Reason: "IdleTimeout", Message: "the session was stopped after " + durations.Format(idle) + " with nothing sent to it"}
		default:
			continue
		}
		if err := b.Machines.release(ctx, x.Name, route); err != nil {
			return out, err
		}
		b.forget(route)
		out = append(out, api.EndedSession{OrderID: cm.Data[claimOrder], Status: st})
	}
	return out, nil
}
