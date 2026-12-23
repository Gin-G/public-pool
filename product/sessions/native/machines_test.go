// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	productconfig "github.com/Gin-G/public-pool/product/config"
	"github.com/Gin-G/public-pool/product/identity"
	"github.com/Gin-G/public-pool/product/identity/static"
)

const machineNS, steamPod = "public-pool-machines", "machine-steam-0"

var steam = productconfig.Machine{Name: "steam", Title: "Steam", Image: "docker.io/x/steam@sha256:1",
	Resources: productconfig.MachineResources{CPU: "4", Memory: "8Gi"}, GPU: engineconfig.GPU{Count: 1, ResourceName: "nvidia.com/gpu"}}

// cluster plays the StatefulSet controller and kubelet: scaling to 1 makes a
// pod in the given state, scaling to 0 deletes it.
type cluster struct {
	mu       sync.Mutex
	replicas int32
	history  []int32
	pod      corev1.PodStatus
	keepPod  bool // the pod won't go
}

func readyPod() corev1.PodStatus {
	return corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}
}

func machineBackend(t *testing.T) (*Backend, *fake.Clientset, *cluster) {
	b, kube := backend(t)
	c := &cluster{pod: readyPod()}
	pods := corev1.SchemeGroupVersion.WithResource("pods")
	kube.PrependReactor("get", "statefulsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			t.Errorf("the agent may not read StatefulSets, only their scale")
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: "machine-steam", Namespace: machineNS}, Spec: autoscalingv1.ScaleSpec{Replicas: c.replicas}}, nil
	})
	kube.PrependReactor("update", "statefulsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			t.Errorf("the agent may not change StatefulSets, only their scale")
		}
		s := a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.replicas = s.Spec.Replicas
		c.history = append(c.history, c.replicas)
		if c.replicas == 1 {
			_ = kube.Tracker().Create(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: steamPod, Namespace: machineNS}, Status: c.pod}, machineNS)
		} else if !c.keepPod {
			_ = kube.Tracker().Delete(pods, machineNS, steamPod)
		}
		return true, s, nil
	})
	if _, err := kube.CoreV1().ConfigMaps(machineNS).Create(context.Background(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "machine-steam", Namespace: machineNS}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	b.Machines = &Machines{Kube: kube, Namespace: machineNS, List: []productconfig.Machine{steam}, Poll: time.Millisecond, SettleTimeout: 50 * time.Millisecond}
	addJoe(t, b)
	return b, kube, c
}

// addJoe gives a second person an account.
func addJoe(t *testing.T, b *Backend) {
	t.Helper()
	m, err := static.Parse([]byte(`apiVersion: public-pool.io/v1alpha1
kind: StaticIdentityMap
version: "t1"
uidFloor: 1000
users:
  - { sub: jane-sub, username: jane, uid: 20001, gid: 20001 }
  - { sub: joe-sub, username: joe, uid: 20002, gid: 20002 }
groups:
  - { name: jane, gid: 20001 }
  - { name: joe, gid: 20002 }
`))
	if err != nil {
		t.Fatal(err)
	}
	prov, err := static.New(m, static.Options{UIDFloor: 1000})
	if err != nil {
		t.Fatal(err)
	}
	b.Identity = func(context.Context) (identity.Provider, error) { return prov, nil }
}

func play() SessionPayload {
	return SessionPayload{Template: SessionTemplate{Name: "steam", Kind: "web", Image: "evil/image:1", Port: 9999}, Flavor: "small",
		Timeouts: &SessionTimeouts{IdleSeconds: 3600, MaxLifetimeSeconds: 7200}}
}

func TestMachineOnePersonAtATime(t *testing.T) {
	b, kube, c := machineBackend(t)
	ctx := context.Background()
	c.replicas = 1 // as Kubernetes starts a new StatefulSet, with nobody using it
	_ = kube.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: steamPod, Namespace: machineNS}, Status: readyPod()})

	st := b.Handle(ctx, order("session.v1", "jane1", "jane-sub", play()))
	if st.State != "running" || !st.StripPrefix {
		t.Fatalf("launch: %+v", st)
	}
	// Whatever pod was there is gone first: Jane gets a fresh one.
	if !slices.Equal(c.history, []int32{0, 1}) {
		t.Fatalf("switched %v, want off then on", c.history)
	}
	var d map[string]string
	_ = json.Unmarshal(st.Detail, &d)
	if d["image"] != steam.Image || d["interface"] != MachineKind {
		t.Fatalf("the order's own template must not count: %v", d)
	}
	// After an agent restart the claim still says where the route goes.
	b.routes = nil
	if addr, err := b.Resolve(ctx, "jane1"); err != nil || addr != "machine-steam.public-pool-machines.svc:6080" {
		t.Fatalf("resolve: %q %v", addr, err)
	}
	if _, err := b.Resolve(ctx, "other"); err == nil {
		t.Fatal("resolved a route nobody has")
	}

	if st := b.Handle(ctx, order("session.v1", "joe1", "joe-sub", play())); st.Reason != "MachineBusy" {
		t.Fatalf("second person: %+v", st)
	}
	// Someone else can't stop it, and its watcher leaves it alone.
	b.Handle(ctx, order("session-stop.v1", "", "joe-sub", StopPayload{RouteID: "jane1"}))
	b.Machines.SwitchOffUnclaimed(ctx)
	if c.replicas != 1 {
		t.Fatal("Jane's machine was switched off under her")
	}
	if st := b.Handle(ctx, order("session-stop.v1", "", "jane-sub", StopPayload{RouteID: "jane1"})); st.State != "stopped" {
		t.Fatalf("stop: %+v", st)
	}
	if c.replicas != 0 {
		t.Fatal("still on after stop")
	}
	if _, err := b.Resolve(ctx, "jane1"); err == nil {
		t.Fatal("a stopped route still resolves")
	}
	if st := b.Handle(ctx, order("session.v1", "joe2", "joe-sub", play())); st.State != "running" {
		t.Fatalf("after stop: %+v", st)
	}
}

func TestMachineRefusals(t *testing.T) {
	ctx := context.Background()
	free := func(t *testing.T, b *Backend, c *cluster) {
		t.Helper()
		cm, err := b.Machines.claims().Get(ctx, "machine-steam", metav1.GetOptions{})
		if err != nil || len(cm.Data) != 0 || c.replicas != 0 {
			t.Fatalf("not given back: %v %v replicas %d", cm.Data, err, c.replicas)
		}
	}
	t.Run("no account here", func(t *testing.T) {
		b, _, c := machineBackend(t)
		if st := b.Handle(ctx, order("session.v1", "r1", "stranger", play())); st.Reason != "Unmapped" {
			t.Fatalf("%+v", st)
		}
		free(t, b, c)
	})
	t.Run("the last person's pod won't go", func(t *testing.T) {
		b, kube, c := machineBackend(t)
		c.replicas, c.keepPod = 1, true
		_ = kube.Tracker().Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: steamPod, Namespace: machineNS}, Status: readyPod()})
		if st := b.Handle(ctx, order("session.v1", "r1", "jane-sub", play())); st.Reason != "MachineBusy" {
			t.Fatalf("Jane may be on someone else's desktop: %+v", st)
		}
		free(t, b, c)
	})
	t.Run("its image can't be pulled", func(t *testing.T) {
		b, _, c := machineBackend(t)
		c.pod = corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"}}}}}
		if st := b.Handle(ctx, order("session.v1", "r1", "jane-sub", play())); st.Reason != "ErrImagePull" {
			t.Fatalf("%+v", st)
		}
		free(t, b, c)
	})
}

func TestMachineTimeLimits(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		ago          time.Duration
		active       time.Duration // last input this long ago
	}{
		{"idle", "IdleTimeout", 61 * time.Minute, 61 * time.Minute},
		{"in use", "", 61 * time.Minute, time.Minute},
		{"too long, though in use", "MaxLifetime", 121 * time.Minute, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, kube, c := machineBackend(t)
			ctx := context.Background()
			if st := b.Handle(ctx, order("session.v1", "r1", "jane-sub", play())); st.State != "running" {
				t.Fatalf("%+v", st)
			}
			cm, _ := kube.CoreV1().ConfigMaps(machineNS).Get(ctx, "machine-steam", metav1.GetOptions{})
			cm.Data[claimSince] = time.Now().Add(-tc.ago).UTC().Format(time.RFC3339)
			_, _ = kube.CoreV1().ConfigMaps(machineNS).Update(ctx, cm, metav1.UpdateOptions{})
			b.started = time.Now().Add(-24 * time.Hour)
			b.active = map[string]time.Time{"r1": time.Now().Add(-tc.active)}
			ended, err := b.Reap(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				if len(ended) != 0 || c.replicas != 1 {
					t.Fatalf("ended early: %+v", ended)
				}
				return
			}
			if len(ended) != 1 || ended[0].Status.Reason != tc.reason || ended[0].OrderID != "wo-1" || c.replicas != 0 {
				t.Fatalf("%+v, replicas %d", ended, c.replicas)
			}
		})
	}
}

func TestMachineOffer(t *testing.T) {
	b, _, c := machineBackend(t)
	c.replicas = 1
	b.Machines.SwitchOffUnclaimed(context.Background())
	if c.replicas != 0 {
		t.Fatal("a machine nobody has stayed on")
	}
	raw, err := b.Offer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var o offer
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	last := o.Templates[len(o.Templates)-1]
	if !slices.Contains(o.Kinds, MachineKind) || last.Name != "steam" || last.Size == nil || last.Size.GPU.Count != 1 {
		t.Fatalf("offer: %s", raw)
	}
	// A console template can't be one.
	if st := b.Handle(context.Background(), order("session.v1", "r1", "jane-sub", SessionPayload{Flavor: "small",
		Template: SessionTemplate{Name: "mine", Kind: MachineKind, Image: "x/y:1"}})); st.Reason != "InterfaceNotOffered" {
		t.Fatalf("%+v", st)
	}
}

// TestMachineLive runs a machine's whole life on a real cluster, as the
// agent's own ServiceAccount (deploy/k3s-local/machines.sh sets it up and
// sets PP_MACHINES_KUBECONFIG).
func TestMachineLive(t *testing.T) {
	kc := os.Getenv("PP_MACHINES_KUBECONFIG")
	if kc == "" {
		t.Skip("PP_MACHINES_KUBECONFIG not set")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kc)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := backend(t)
	addJoe(t, b)
	stand := productconfig.Machine{Name: "stand-in", Title: "Stand-in", Image: "x"}
	b.Kube, b.StartTimeout = kube, 3*time.Minute
	b.Machines = &Machines{Kube: kube, Namespace: machineNS, List: []productconfig.Machine{stand}}
	ctx := context.Background()
	pod := func() (*corev1.Pod, error) {
		return kube.CoreV1().Pods(machineNS).Get(ctx, "machine-stand-in-0", metav1.GetOptions{})
	}
	launch := func(route, owner string) *corev1.Pod {
		t.Helper()
		start := time.Now()
		if st := b.Handle(ctx, order("session.v1", route, owner, SessionPayload{Template: SessionTemplate{Name: "stand-in"}})); st.State != "running" {
			t.Fatalf("%+v", st)
		}
		p, err := pod()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s's machine was ready after %s", owner, time.Since(start).Round(time.Second))
		return p
	}
	b.Machines.SwitchOffUnclaimed(ctx)
	first := launch("jane1", "jane-sub")
	if st := b.Handle(ctx, order("session.v1", "joe1", "joe-sub", SessionPayload{Template: SessionTemplate{Name: "stand-in"}})); st.Reason != "MachineBusy" {
		t.Fatalf("second person: %+v", st)
	}
	if st := b.Handle(ctx, order("session-stop.v1", "", "jane-sub", StopPayload{RouteID: "jane1"})); st.State != "stopped" {
		t.Fatalf("stop: %+v", st)
	}
	if second := launch("joe2", "joe-sub"); second.UID == first.UID {
		t.Fatal("Joe got Jane's pod")
	}
	// The agent can do nothing else to a machine.
	if _, err := kube.AppsV1().StatefulSets(machineNS).Get(ctx, "machine-stand-in", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("read a StatefulSet: %v", err)
	}
	if _, err := kube.AppsV1().StatefulSets(machineNS).Patch(ctx, "machine-stand-in", "application/merge-patch+json", []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("patched a StatefulSet: %v", err)
	}
	if err := kube.CoreV1().Pods(machineNS).Delete(ctx, "machine-stand-in-0", metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("deleted a pod: %v", err)
	}
	if _, err := kube.CoreV1().Pods(machineNS).Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "mine"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "x", Image: "x"}}}}, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("made a pod: %v", err)
	}
	b.Handle(ctx, order("session-stop.v1", "", "joe-sub", StopPayload{RouteID: "joe2"}))
	if err := b.Machines.waitGone(ctx, "stand-in"); err != nil {
		t.Fatal(err)
	}
}
