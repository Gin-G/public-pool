// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"

	"k8s.io/apimachinery/pkg/api/resource"
)

var sizeNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,30}[a-z0-9])?$`)

// Check reports whether a size fits the limits (ADR-0021). Used by the hub
// when a site admin edits sizes, and by the agent before it runs one: its
// errors are fit to show to people.
func (l SizeLimits) Check(f Flavor) error {
	if !sizeNameRE.MatchString(f.Name) {
		return errors.New("a size's name must be lowercase letters, digits and '-' (like gpu-large)")
	}
	for _, q := range []struct{ what, val, max string }{
		{"CPU", f.CPU, l.MaxCPU},
		{"memory", f.Memory, l.MaxMemory},
		{"disk", f.EphemeralStorage, l.MaxEphemeralStorage},
	} {
		v, err := resource.ParseQuantity(q.val)
		if err != nil || v.Sign() <= 0 {
			return fmt.Errorf("%s must be a positive Kubernetes quantity (like 2, 500m, 8Gi), not %q", q.what, q.val)
		}
		if q.max == "" {
			continue
		}
		m, err := resource.ParseQuantity(q.max)
		if err != nil {
			return fmt.Errorf("this site's %s limit %q isn't a valid quantity", q.what, q.max)
		}
		if v.Cmp(m) > 0 {
			return fmt.Errorf("%s %s is over this site's limit of %s", q.what, q.val, q.max)
		}
	}
	if f.GPU.Count < 0 {
		return errors.New("GPUs can't be negative")
	}
	if f.GPU.Count > 0 {
		if f.GPU.Count > l.MaxGPUs {
			return fmt.Errorf("%d GPUs is over this site's limit of %d", f.GPU.Count, l.MaxGPUs)
		}
		if !slices.Contains(l.GPUResources, f.GPU.ResourceName) {
			if len(l.GPUResources) == 0 {
				return errors.New("this site doesn't offer GPUs (engine.site.capacity.limits.gpuResources is empty)")
			}
			return fmt.Errorf("this site offers GPUs as %v, not %q", l.GPUResources, f.GPU.ResourceName)
		}
	}
	for k, v := range f.NodeSelector {
		if !slices.Contains(l.NodeSelectorKeys, k) {
			return fmt.Errorf("this site doesn't allow selecting nodes by %q (engine.site.capacity.limits.nodeSelectorKeys)", k)
		}
		if v == "" || len(v) > 63 {
			return fmt.Errorf("node selector %s needs a value", k)
		}
	}
	return nil
}
