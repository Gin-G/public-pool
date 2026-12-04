// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package allocate implements the "allocate" identity provider: each pool
// subject gets its own uid (and a per-user group with gid = uid) from a range
// the site configures, the first time it launches here. For sites without
// real POSIX accounts for their users; sites that have them keep "static".
//
// Allocations live at the site, in one ConfigMap in the agent's namespace:
//
//	next:      the next uid to hand out. It only grows: a uid is never reused,
//	           even if an entry is deleted by hand.
//	s-<hash>:  a subject's uid, and username: "<uid>:<username>" (or just
//	           "<uid>", meaning rp<uid>). <hash> is base32(sha256(sub))[:26],
//	           so the ConfigMap holds no subjects and keys stay valid keys.
//
// The username comes from the person's email when the hub sends it
// (jdoe@example.org → jdoe; jdoe2 if taken), else rp<uid>. Someone who got a
// uid before the hub sent emails gets their readable name on their next
// launch; their uid never changes.
//
// Writes carry the ConfigMap's resourceVersion (optimistic concurrency) and
// retry on conflict, so concurrent launches never hand out one uid twice.
//
// Who may launch at all is the hub's decision (site access, ADR-0017); this
// provider maps whoever the hub sends.
package allocate

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool-src/product/identity"
)

const (
	keyNext   = "next"
	keyPrefix = "s-"
	// MinUID keeps allocated uids clear of system accounts.
	MinUID = 1000
	// MaxRange bounds the range so a typo can't claim most of the uid space.
	MaxRange = 1_000_000
	maxUID   = 2147483647
	retries  = 20
)

// Options configures the provider.
type Options struct {
	Kube      kubernetes.Interface
	Namespace string
	// ConfigMap holds the allocations; created on first use.
	ConfigMap string
	UIDStart  int64
	UIDEnd    int64 // inclusive
	// UIDFloor is publicPool.identityMapping.uidFloor; the range must sit at or above it.
	UIDFloor int64
	// Labels go on the ConfigMap when it is created.
	Labels map[string]string
}

func (o Options) floor() int64 { return max(o.UIDFloor, MinUID) }

// Validate checks the range and names.
func (o Options) Validate() error {
	switch {
	case o.Kube == nil || o.Namespace == "" || o.ConfigMap == "":
		return errors.New("allocate: kube client, namespace and ConfigMap name are required")
	case o.UIDStart < o.floor():
		return fmt.Errorf("allocate: uidStart %d is below %d", o.UIDStart, o.floor())
	case o.UIDEnd < o.UIDStart:
		return fmt.Errorf("allocate: uidEnd %d is below uidStart %d", o.UIDEnd, o.UIDStart)
	case o.UIDEnd-o.UIDStart > MaxRange:
		return fmt.Errorf("allocate: range %d-%d is wider than %d", o.UIDStart, o.UIDEnd, MaxRange)
	case o.UIDEnd > maxUID:
		return fmt.Errorf("allocate: uidEnd %d is above %d", o.UIDEnd, maxUID)
	}
	return nil
}

// Provider allocates uids. Safe for concurrent use.
type Provider struct {
	o       Options
	mu      sync.Mutex
	version string
}

// New validates o and returns a provider. It doesn't touch the cluster.
func New(o Options) (*Provider, error) {
	if err := o.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", identity.ErrInvalid, err)
	}
	return &Provider{o: o, version: "allocate"}, nil
}

// Key is the ConfigMap key for a subject.
func Key(sub string) string {
	sum := sha256.Sum256([]byte(sub))
	return keyPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))[:26]
}

// Username is the default POSIX name for an allocated uid.
func Username(uid int64) string { return "rp" + strconv.FormatInt(uid, 10) }

// reserved names an allocated user must never take: they'd shadow system or
// image accounts in the session's /etc/passwd.
var reserved = map[string]bool{"root": true, "daemon": true, "bin": true, "sys": true, "sync": true, "games": true,
	"man": true, "lp": true, "mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true, "backup": true,
	"list": true, "irc": true, "nobody": true, "nogroup": true, "admin": true, "ubuntu": true, "debian": true,
	"jovyan": true, "coder": true, "node": true, "postgres": true, "systemd-network": true, "messagebus": true}

// nameFromEmail turns an email's local part into a POSIX-safe base name
// (lowercase letters, digits, '_' and '-', starting with a letter or '_',
// at most 28 characters to leave room for a numeric suffix). "" if none.
func nameFromEmail(email string) string {
	local, _, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok || local == "" {
		return ""
	}
	if i := strings.IndexByte(local, '+'); i > 0 {
		local = local[:i] // alias tags (name+tag@) aren't part of the name
	}
	var b strings.Builder
	for _, r := range local {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == '.':
			b.WriteRune('_')
		}
	}
	n := strings.Trim(b.String(), "-")
	if n == "" {
		return ""
	}
	if n[0] >= '0' && n[0] <= '9' || n[0] == '-' {
		n = "u" + n
	}
	if len(n) > 28 {
		n = n[:28]
	}
	return n
}

// entry is one allocation: "uid" or "uid:username".
func parseEntry(v string) (uid int64, name string, err error) {
	u, n, _ := strings.Cut(v, ":")
	uid, err = strconv.ParseInt(u, 10, 64)
	if err == nil && n == "" {
		n = Username(uid)
	}
	return uid, n, err
}

// unique picks base, base2, base3, ... not used by another entry.
func unique(cm *corev1.ConfigMap, base, self string) string {
	taken := map[string]bool{}
	for k, v := range cm.Data {
		if strings.HasPrefix(k, keyPrefix) && k != self {
			if _, n, err := parseEntry(v); err == nil {
				taken[n] = true
			}
		}
	}
	for i := 1; ; i++ {
		n := base
		if i > 1 {
			n = base + strconv.Itoa(i)
		}
		if !taken[n] && !reserved[n] {
			return n
		}
	}
}

// Resolve returns the subject's identity, allocating a uid on first use. A
// verified-or-not email in Claims["email"] (sent by the hub) names them.
func (p *Provider) Resolve(ctx context.Context, id identity.PoolIdentity) (identity.SiteIdentity, error) {
	if id.Sub == "" {
		return identity.SiteIdentity{}, identity.ErrUnmapped
	}
	uid, name, err := p.allocate(ctx, Key(id.Sub), nameFromEmail(id.Claims["email"]))
	if err != nil {
		return identity.SiteIdentity{}, err
	}
	return identity.SiteIdentity{Username: name, UID: uid, GID: uid, GroupNames: map[int64]string{uid: name}}, nil
}

func (p *Provider) seen(rv string) {
	p.mu.Lock()
	p.version = "allocate:" + rv
	p.mu.Unlock()
}

func (p *Provider) allocate(ctx context.Context, key, base string) (int64, string, error) {
	cms := p.o.Kube.CoreV1().ConfigMaps(p.o.Namespace)
	for range retries {
		cm, err := cms.Get(ctx, p.o.ConfigMap, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			name := Username(p.o.UIDStart)
			if base != "" && !reserved[base] {
				name = base
			}
			fresh := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: p.o.ConfigMap, Namespace: p.o.Namespace, Labels: p.o.Labels},
				Data:       map[string]string{keyNext: strconv.FormatInt(p.o.UIDStart+1, 10), key: strconv.FormatInt(p.o.UIDStart, 10) + ":" + name},
			}
			created, err := cms.Create(ctx, fresh, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				continue // someone else created it first: read theirs
			}
			if err != nil {
				return 0, "", fmt.Errorf("%w: creating ConfigMap %s: %w", identity.ErrProviderUnavailable, p.o.ConfigMap, err)
			}
			p.seen(created.ResourceVersion)
			return p.o.UIDStart, name, nil
		}
		if err != nil {
			return 0, "", fmt.Errorf("%w: reading ConfigMap %s: %w", identity.ErrProviderUnavailable, p.o.ConfigMap, err)
		}
		if v, ok := cm.Data[key]; ok {
			uid, name, err := parseEntry(v)
			if err != nil || uid < p.o.floor() || uid > maxUID {
				return 0, "", fmt.Errorf("%w: ConfigMap %s has a bad uid %q for this person", identity.ErrInvalid, p.o.ConfigMap, v)
			}
			// Named rp<uid> before the hub sent emails: take the readable name
			// now (the uid stays). Otherwise the name is settled.
			if base == "" || name != Username(uid) {
				p.seen(cm.ResourceVersion)
				return uid, name, nil
			}
			cm = cm.DeepCopy()
			name = unique(cm, base, key)
			cm.Data[key] = strconv.FormatInt(uid, 10) + ":" + name
			updated, err := cms.Update(ctx, cm, metav1.UpdateOptions{})
			if apierrors.IsConflict(err) {
				continue
			}
			if err != nil {
				return 0, "", fmt.Errorf("%w: updating ConfigMap %s: %w", identity.ErrProviderUnavailable, p.o.ConfigMap, err)
			}
			p.seen(updated.ResourceVersion)
			return uid, name, nil
		}
		next, err := p.next(cm)
		if err != nil {
			return 0, "", err
		}
		if next > p.o.UIDEnd {
			return 0, "", fmt.Errorf("%w: this site's uid range %d-%d is used up; the site admin can widen publicPool.identityMapping.allocate",
				identity.ErrUnmapped, p.o.UIDStart, p.o.UIDEnd)
		}
		cm = cm.DeepCopy()
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		name := Username(next)
		if base != "" {
			name = unique(cm, base, key)
		}
		cm.Data[key] = strconv.FormatInt(next, 10) + ":" + name
		cm.Data[keyNext] = strconv.FormatInt(next+1, 10)
		updated, err := cms.Update(ctx, cm, metav1.UpdateOptions{}) // carries resourceVersion: a stale write conflicts
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return 0, "", fmt.Errorf("%w: updating ConfigMap %s: %w", identity.ErrProviderUnavailable, p.o.ConfigMap, err)
		}
		p.seen(updated.ResourceVersion)
		return next, name, nil
	}
	return 0, "", fmt.Errorf("%w: ConfigMap %s kept changing; try again", identity.ErrProviderUnavailable, p.o.ConfigMap)
}

// next is the next free uid: "next", but past every uid already listed (in
// case "next" was edited by hand), and never below uidStart.
func (p *Provider) next(cm *corev1.ConfigMap) (int64, error) {
	n := p.o.UIDStart
	if v, ok := cm.Data[keyNext]; ok {
		x, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: ConfigMap %s has a bad %q value %q", identity.ErrInvalid, p.o.ConfigMap, keyNext, v)
		}
		n = max(n, x)
	}
	for k, v := range cm.Data {
		if !strings.HasPrefix(k, keyPrefix) {
			continue
		}
		if x, _, err := parseEntry(v); err == nil && x >= n {
			n = x + 1
		}
	}
	return n, nil
}

// Health reports whether the allocations ConfigMap can be read (absent is fine).
func (p *Provider) Health(ctx context.Context) error {
	_, err := p.o.Kube.CoreV1().ConfigMaps(p.o.Namespace).Get(ctx, p.o.ConfigMap, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %w", identity.ErrProviderUnavailable, err)
	}
	return nil
}

// Version is "allocate:<resourceVersion>" of the allocations last read or written.
func (p *Provider) Version() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.version
}

// Count is how many subjects have a uid in an allocations ConfigMap (preflight).
func Count(cm *corev1.ConfigMap) (n int) {
	for k := range cm.Data {
		if strings.HasPrefix(k, keyPrefix) {
			n++
		}
	}
	return n
}
