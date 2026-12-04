// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package allocate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Gin-G/public-pool-src/product/identity"
)

const ns, name = "rp", "rp-identity-allocations"

// strictRV makes the fake clientset act like the API server for ConfigMaps:
// an update must carry the current resourceVersion, and every write bumps it.
// The first failUpdates updates conflict regardless.
func strictRV(c *fake.Clientset, failUpdates int) {
	var mu sync.Mutex
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	rv := 100
	c.PrependReactor("get", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		g := a.(k8stesting.GetAction)
		o, err := c.Tracker().Get(gvr, g.GetNamespace(), g.GetName())
		if err != nil {
			return true, nil, err
		}
		return true, o.DeepCopyObject(), nil
	})
	c.PrependReactor("create", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		cm := a.(k8stesting.CreateAction).GetObject().(*corev1.ConfigMap).DeepCopy()
		if _, err := c.Tracker().Get(gvr, cm.Namespace, cm.Name); err == nil {
			return true, nil, apierrors.NewAlreadyExists(gvr.GroupResource(), cm.Name)
		}
		rv++
		cm.ResourceVersion = strconv.Itoa(rv)
		return true, cm.DeepCopy(), c.Tracker().Create(gvr, cm, cm.Namespace)
	})
	c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		cm := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).DeepCopy()
		if failUpdates > 0 {
			failUpdates--
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), cm.Name, errors.New("forced"))
		}
		cur, err := c.Tracker().Get(gvr, cm.Namespace, cm.Name)
		if err != nil {
			return true, nil, err
		}
		if cur.(*corev1.ConfigMap).ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), cm.Name, errors.New("stale resourceVersion"))
		}
		rv++
		cm.ResourceVersion = strconv.Itoa(rv)
		return true, cm.DeepCopy(), c.Tracker().Update(gvr, cm, cm.Namespace)
	})
}

func newClient(failUpdates int, objs ...runtime.Object) *fake.Clientset {
	c := fake.NewClientset()
	strictRV(c, failUpdates)
	ctx := context.Background()
	for _, o := range objs {
		if _, err := c.CoreV1().ConfigMaps(ns).Create(ctx, o.(*corev1.ConfigMap), metav1.CreateOptions{}); err != nil {
			panic(err)
		}
	}
	return c
}

func newProvider(t *testing.T, c *fake.Clientset, start, end int64) *Provider {
	t.Helper()
	p, err := New(Options{Kube: c, Namespace: ns, ConfigMap: name, UIDStart: start, UIDEnd: end, UIDFloor: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func resolve(t *testing.T, p *Provider, sub string) identity.SiteIdentity {
	t.Helper()
	id, err := p.Resolve(context.Background(), identity.PoolIdentity{Sub: sub})
	if err != nil {
		t.Fatalf("%s: %v", sub, err)
	}
	return id
}

func TestStableAndDistinct(t *testing.T) {
	c := newClient(0)
	p := newProvider(t, c, 200000, 200009)
	a := resolve(t, p, "alice")
	if a.UID != 200000 || a.GID != 200000 || a.Username != "rp200000" || a.GroupNames[200000] != "rp200000" {
		t.Fatalf("alice: %+v", a)
	}
	b := resolve(t, p, "bob")
	again := resolve(t, newProvider(t, c, 200000, 200009), "alice")
	if b.UID != 200001 || again.UID != a.UID {
		t.Fatalf("bob %d, alice again %d", b.UID, again.UID)
	}
	cm, _ := c.CoreV1().ConfigMaps(ns).Get(context.Background(), name, metav1.GetOptions{})
	for k, v := range cm.Data {
		if k == "alice" || k == "bob" || v == "alice" || v == "bob" {
			t.Fatal("subjects must not be stored in the clear")
		}
	}
	if Count(cm) != 2 || p.Version() != "allocate:"+cm.ResourceVersion {
		t.Fatalf("count %d version %q (rv %s)", Count(cm), p.Version(), cm.ResourceVersion)
	}
}

func TestNeverReused(t *testing.T) {
	c := newClient(0)
	p := newProvider(t, c, 200000, 200009)
	for _, s := range []string{"a", "b", "c"} {
		resolve(t, p, s)
	}
	// An admin deletes c's entry and rewinds "next" by hand.
	ctx := context.Background()
	cm, _ := c.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	delete(cm.Data, Key("c"))
	cm.Data["next"] = "200000"
	if _, err := c.CoreV1().ConfigMaps(ns).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Past b, the highest uid still listed; c's 200002 is lost from the map
	// by the admin's edit, which is why "next" normally guards it.
	if d := resolve(t, p, "d"); d.UID != 200002 {
		t.Fatalf("d got %d", d.UID)
	}
	// Without the hand edit, a deleted entry's uid is never handed out again.
	cm, _ = c.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	delete(cm.Data, Key("d"))
	if _, err := c.CoreV1().ConfigMaps(ns).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if e := resolve(t, p, "e"); e.UID != 200003 {
		t.Fatalf("e got %d, want 200003 (d's 200002 retired)", e.UID)
	}
}

func TestExhausted(t *testing.T) {
	p := newProvider(t, newClient(0), 200000, 200001)
	resolve(t, p, "a")
	resolve(t, p, "b")
	if _, err := p.Resolve(context.Background(), identity.PoolIdentity{Sub: "c"}); !errors.Is(err, identity.ErrUnmapped) {
		t.Fatalf("want ErrUnmapped, got %v", err)
	}
	if a := resolve(t, p, "a"); a.UID != 200000 {
		t.Fatalf("existing users still resolve: %+v", a)
	}
}

func TestConflictRetry(t *testing.T) {
	c := newClient(3, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"next": "200000"}})
	if got := resolve(t, newProvider(t, c, 200000, 200009), "a"); got.UID != 200000 {
		t.Fatalf("%+v", got)
	}
	// More conflicts than retries: gives up as unavailable, never guesses.
	c = newClient(retries+1, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{}})
	if _, err := newProvider(t, c, 200000, 200009).Resolve(context.Background(), identity.PoolIdentity{Sub: "a"}); !errors.Is(err, identity.ErrProviderUnavailable) {
		t.Fatalf("want ErrProviderUnavailable, got %v", err)
	}
}

func TestConcurrent(t *testing.T) {
	c := newClient(0)
	const n = 16
	uids := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, _ := New(Options{Kube: c, Namespace: ns, ConfigMap: name, UIDStart: 300000, UIDEnd: 300099})
			id, err := p.Resolve(context.Background(), identity.PoolIdentity{Sub: fmt.Sprintf("user-%d", i)})
			uids[i], errs[i] = id.UID, err
		}()
	}
	wg.Wait()
	seen := map[int64]bool{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("user-%d: %v", i, errs[i])
		}
		if seen[uids[i]] {
			t.Fatalf("uid %d handed out twice", uids[i])
		}
		seen[uids[i]] = true
	}
	if again := resolve(t, newProvider(t, c, 300000, 300099), "user-5"); again.UID != uids[5] {
		t.Fatalf("user-5: %d then %d", uids[5], again.UID)
	}
}

func TestValidate(t *testing.T) {
	c := newClient(0)
	for _, o := range []Options{
		{UIDStart: 500, UIDEnd: 600},
		{UIDStart: 2000, UIDEnd: 1999},
		{UIDStart: 2000, UIDEnd: 2000 + MaxRange + 1},
		{UIDStart: 5000, UIDEnd: 6000, UIDFloor: 10000},
		{UIDStart: maxUID - 10, UIDEnd: maxUID + 1},
	} {
		o.Kube, o.Namespace, o.ConfigMap = c, ns, name
		if _, err := New(o); !errors.Is(err, identity.ErrInvalid) {
			t.Errorf("%+v: want ErrInvalid, got %v", o, err)
		}
	}
	if _, err := New(Options{Kube: c, Namespace: ns, ConfigMap: name, UIDStart: 200000, UIDEnd: 200000}); err != nil {
		t.Errorf("one-uid range: %v", err)
	}
	if _, err := newProvider(t, c, 200000, 200001).Resolve(context.Background(), identity.PoolIdentity{}); !errors.Is(err, identity.ErrUnmapped) {
		t.Errorf("empty sub: %v", err)
	}
}

func TestBadStoredValue(t *testing.T) {
	c := newClient(0, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{Key("a"): "0"}})
	if _, err := newProvider(t, c, 200000, 200009).Resolve(context.Background(), identity.PoolIdentity{Sub: "a"}); !errors.Is(err, identity.ErrInvalid) {
		t.Fatalf("uid 0 must be refused: %v", err)
	}
}

func TestNamesFromEmail(t *testing.T) {
	c := fake.NewClientset()
	strictRV(c, 0)
	p := newProvider(t, c, 200000, 200100)
	ctx := context.Background()
	who := func(sub, email string) identity.SiteIdentity {
		t.Helper()
		id, err := p.Resolve(ctx, identity.PoolIdentity{Sub: sub, Claims: map[string]string{"email": email}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Someone who got a uid before the hub sent emails...
	old, err := p.Resolve(ctx, identity.PoolIdentity{Sub: "early"})
	if err != nil || old.Username != "rp200000" {
		t.Fatalf("no email: %+v %v", old, err)
	}
	// ...keeps the uid and gets a readable name once it arrives.
	if id := who("early", "J.Doe+pool@example.org"); id.UID != 200000 || id.Username != "j_doe" || id.GroupNames[200000] != "j_doe" {
		t.Fatalf("named later: %+v", id)
	}
	if id := who("early", "renamed@example.org"); id.Username != "j_doe" {
		t.Fatalf("a settled name must not change: %+v", id)
	}
	// Clashes get a suffix; reserved and odd names are made safe.
	if id := who("a", "jdoe@example.org"); id.Username != "jdoe" {
		t.Fatalf("first: %+v", id)
	}
	if id := who("b", "jdoe@example.com"); id.Username != "jdoe2" {
		t.Fatalf("clash: %+v", id)
	}
	if id := who("c", "root@example.org"); id.Username != "root2" {
		t.Fatalf("reserved: %+v", id)
	}
	if id := who("d", "42@example.org"); id.Username != "u42" {
		t.Fatalf("leading digit: %+v", id)
	}
	if id := who("e", "not-an-email"); id.Username != "rp200005" {
		t.Fatalf("no usable email: %+v", id)
	}
	// Stable across calls.
	if id := who("b", "jdoe@example.com"); id.Username != "jdoe2" || id.UID != 200002 {
		t.Fatalf("stable: %+v", id)
	}
}
