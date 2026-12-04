// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package checks registers the product's preflight checks on the engine's
// registry (install/docs/preflight.md). Product may import engine; never the reverse.
package checks

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Gin-G/public-pool-src/engine/agent/preflight"
	"github.com/Gin-G/public-pool-src/product/config"
	"github.com/Gin-G/public-pool-src/product/identity/allocate"
	"github.com/Gin-G/public-pool-src/product/identity/static"
)

// Extensions adds the product's CRDs and permissions to the engine checks.
func Extensions(v config.Values) preflight.Extensions {
	im := v.PublicPool.IdentityMapping
	var idPerms []preflight.Permission
	if im.Provider == "allocate" {
		cm := allocationsConfigMap(im)
		idPerms = []preflight.Permission{
			{Verb: "get", Resource: "configmaps", Namespace: preflight.SystemNamespace, Name: cm},
			{Verb: "update", Resource: "configmaps", Namespace: preflight.SystemNamespace, Name: cm},
			// RBAC can't limit create by name; the chart's admission policy does.
			{Verb: "create", Resource: "configmaps", Namespace: preflight.SystemNamespace},
		}
	} else {
		ref := im.Static.Ref
		resource := "configmaps"
		if ref.Kind == "Secret" {
			resource = "secrets"
		}
		idPerms = []preflight.Permission{{Verb: "get", Resource: resource, Namespace: preflight.SystemNamespace, Name: ref.Name}}
	}
	return preflight.Extensions{
		CRDs: []preflight.CRD{
			{Name: "sessions.public-pool.io", Version: "v1alpha1"},
			{Name: "userenvironments.public-pool.io", Version: "v1alpha1"},
			{Name: "datasetmounts.public-pool.io", Version: "v1alpha1"},
		},
		Permissions: append(idPerms,
			preflight.Permission{Verb: "get", Group: "public-pool.io", Resource: "sessions", Namespace: preflight.SystemNamespace},
			preflight.Permission{Verb: "update", Group: "public-pool.io", Resource: "sessions", Subresource: "status", Namespace: preflight.SystemNamespace},
		),
	}
}

func allocationsConfigMap(im config.IdentityMapping) string {
	if im.Allocate.ConfigMap != "" {
		return im.Allocate.ConfigMap
	}
	return config.DefaultAllocationsConfigMap
}

// checkAllocate is PF-IDMAP-LOAD for provider "allocate": the range is valid
// and the allocations ConfigMap (if it exists yet) can be read.
func checkAllocate(ctx context.Context, env *preflight.Env, im config.IdentityMapping) preflight.Outcome {
	cmName := allocationsConfigMap(im)
	o := allocate.Options{Kube: env.Kube, Namespace: env.SystemNamespace, ConfigMap: cmName,
		UIDStart: im.Allocate.UIDStart, UIDEnd: im.Allocate.UIDEnd, UIDFloor: im.UIDFloor}
	if err := o.Validate(); err != nil {
		return preflight.Fail("Invalid", "%v", err)
	}
	cm, err := env.Kube.CoreV1().ConfigMaps(env.SystemNamespace).Get(ctx, cmName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return preflight.Pass("Loaded", "allocating uids %d-%d; none handed out yet (ConfigMap %s is created on the first launch); no preflight identity, so dataset checks will be skipped",
			o.UIDStart, o.UIDEnd, cmName)
	case err != nil:
		return preflight.Fail("ReadFailed", "%v", err)
	}
	return preflight.Pass("Loaded", "allocating uids %d-%d; %d people have one (ConfigMap %s); no preflight identity, so dataset checks will be skipped",
		o.UIDStart, o.UIDEnd, allocate.Count(cm), cmName)
}

// Register adds the product checks implemented so far.
//
// Not implemented yet: PF-SUPPLEMENTAL-GROUPS-POLICY, PF-DATASET-MOUNT/<id>,
// PF-DATASET-OWNER/<id>, PF-HOME-MOUNT-ADMISSION, PF-INTERFACE/<name>.
func Register(r *preflight.Registry, v config.Values) {
	r.MustRegister(checkIdentityMap(v.PublicPool.IdentityMapping))
}

func checkIdentityMap(im config.IdentityMapping) preflight.Check {
	return preflight.Check{
		ID:        "PF-IDMAP-LOAD",
		Severity:  preflight.Blocking,
		Gates:     []string{"all sessions"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *preflight.Env) preflight.Outcome {
			if im.Provider == "allocate" {
				return checkAllocate(ctx, env, im)
			}
			if im.Provider != "static" {
				return preflight.Fail("ProviderNotImplemented", "identityMapping.provider %q is not implemented yet (ADR-0004); static and allocate are", im.Provider)
			}
			ref := im.Static.Ref
			if ref.Name == "" {
				return preflight.Fail("NotConfigured", "publicPool.identityMapping.static.ref.name is empty")
			}
			data, err := readRef(ctx, env, ref)
			if err != nil {
				if apierrors.IsNotFound(err) {
					return preflight.Fail("NotFound", "%s %s/%s not found", ref.Kind, env.SystemNamespace, ref.Name)
				}
				return preflight.Fail("ReadFailed", "%v", err)
			}
			m, err := static.Parse(data)
			if err != nil {
				return preflight.Fail("ParseError", "%v", err)
			}
			if errs := m.Validate(static.Options{UIDFloor: im.UIDFloor, AllowSharedUID: im.AllowSharedUID}); len(errs) > 0 {
				return preflight.Fail("Invalid", "%d problem(s): %s", len(errs), joinErrs(errs))
			}
			msg := fmt.Sprintf("map version %q: %d users, %d groups", m.Version, len(m.Users), len(m.Groups))
			if id, ok := m.PreflightIdentity(); ok {
				msg += fmt.Sprintf("; preflight identity uid %d", id.UID)
			} else {
				msg += "; no preflight identity, so dataset checks will be skipped"
			}
			return preflight.Pass("Loaded", "%s", msg)
		},
	}
}

func readRef(ctx context.Context, env *preflight.Env, ref config.Ref) ([]byte, error) {
	switch ref.Kind {
	case "", "ConfigMap":
		cm, err := env.Kube.CoreV1().ConfigMaps(env.SystemNamespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if s, ok := cm.Data[ref.Key]; ok {
			return []byte(s), nil
		}
	case "Secret":
		s, err := env.Kube.CoreV1().Secrets(env.SystemNamespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if b, ok := s.Data[ref.Key]; ok {
			return b, nil
		}
	default:
		return nil, fmt.Errorf("static.ref.kind must be ConfigMap or Secret, got %q", ref.Kind)
	}
	return nil, fmt.Errorf("%s %s/%s has no key %q", ref.Kind, env.SystemNamespace, ref.Name, ref.Key)
}

func joinErrs(errs []error) string {
	s := make([]string, len(errs))
	for i, e := range errs {
		s[i] = e.Error()
	}
	return strings.Join(s, "; ")
}
