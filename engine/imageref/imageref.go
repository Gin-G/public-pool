// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package imageref checks container image references: pinned (a tag or a
// digest, never "latest") and from an allowed registry. Used by the hub's
// site templates (ADR-0034) and by site agents before they run one.
package imageref

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// repository[:tag][@sha256:<64 hex>]: lowercase repository path with an
// optional registry host (and port).
var imageRE = regexp.MustCompile(`^([a-z0-9]+([._-][a-z0-9]+)*(:[0-9]+)?/)?[a-z0-9]+([._/-][a-z0-9]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// Check requires a well-formed reference with a tag or a digest, and refuses
// the "latest" tag without a digest. Its errors are fit to show to people.
func Check(image string) error {
	if !imageRE.MatchString(image) {
		return errors.New("the image must look like registry/repository:tag or registry/repository@sha256:<digest>")
	}
	last := image[strings.LastIndexByte(image, '/')+1:]
	repo, digest, _ := strings.Cut(last, "@")
	_, tag, hasTag := strings.Cut(repo, ":")
	if !hasTag && digest == "" {
		return errors.New("pin the image: give it a tag or a digest")
	}
	if hasTag && tag == "latest" && digest == "" {
		return errors.New(`don't use the "latest" tag: pin a version or a digest, so sites know exactly what they run`)
	}
	return nil
}

// Registry is the registry an image comes from (docker.io when it names none).
func Registry(image string) string {
	first, _, ok := strings.Cut(image, "/")
	if !ok || !(strings.ContainsAny(first, ".:") || first == "localhost") {
		return "docker.io"
	}
	return first
}

// Canonical names the image with its registry, as the site's admission
// fence matches it (ADR-0028 §2): an image that names no registry is
// Docker Hub's, "codercom/code-server:4" → "docker.io/codercom/code-server:4".
func Canonical(image string) string {
	if Registry(image) == "docker.io" && !strings.HasPrefix(image, "docker.io/") {
		return "docker.io/" + image
	}
	return image
}

// Pinned: the image is pinned by digest (@sha256:…), not only by a tag.
func Pinned(image string) bool { return strings.Contains(image, "@sha256:") }

// Repository is the image's repository with its registry, lowercase,
// without tag or digest: "codercom/code-server:4@sha256:…" →
// "docker.io/codercom/code-server".
func Repository(image string) string {
	repo := strings.ToLower(Canonical(image))
	if i := strings.IndexByte(repo, '@'); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndexByte(repo, ':'); i > strings.LastIndexByte(repo, '/') {
		repo = repo[:i]
	}
	return repo
}

// Digest is the image's "sha256:…" digest, or "" if it has none.
func Digest(image string) string {
	_, d, ok := strings.Cut(image, "@")
	if !ok {
		return ""
	}
	return d
}

// Pins are a site's chosen image versions, by repository (ADR-0032): each
// a well-formed reference pinned by digest, one per repository.
type Pins map[string]string

// ParsePins checks a site's pins: each pinned by digest, from an allowed
// registry, at most one per repository.
func ParsePins(refs []string, allowed []string) (Pins, error) {
	p := Pins{}
	for _, r := range refs {
		r = strings.TrimSpace(r)
		if err := Check(r); err != nil {
			return nil, fmt.Errorf("image pin %q: %w", r, err)
		}
		if !Pinned(r) {
			return nil, fmt.Errorf("image pin %q: pin a digest (@sha256:…), not only a tag", r)
		}
		if !RegistryAllowed(r, allowed) {
			return nil, fmt.Errorf("image pin %q: its registry isn't in allowedRegistries", r)
		}
		repo := Repository(r)
		if _, dup := p[repo]; dup {
			return nil, fmt.Errorf("image pins: %s is pinned twice", repo)
		}
		p[repo] = Canonical(r)
	}
	return p, nil
}

// For is the site's pinned version of image's repository, if it pins one.
func (p Pins) For(image string) (string, bool) {
	r, ok := p[Repository(image)]
	return r, ok
}

// RegistryAllowed: allowed lists registries ("quay.io"), path prefixes
// ("ghcr.io/my-org") or repositories ("docker.io/codercom/code-server").
// An entry matches at a path boundary only. Empty allows nothing (ADR-0026);
// "*" allows any registry (ADR-0034). Images that name no registry are
// Docker Hub's: "codercom/code-server" matches "docker.io/codercom/code-server".
func RegistryAllowed(image string, allowed []string) bool {
	if AnyRegistry(allowed) {
		return true
	}
	reg := Registry(image)
	img := strings.ToLower(image)
	if reg == "docker.io" && !strings.HasPrefix(img, "docker.io/") {
		img = "docker.io/" + img
	}
	// The repository without its tag or digest.
	repo := img
	if i := strings.IndexByte(repo, '@'); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndexByte(repo, ':'); i > strings.LastIndexByte(repo, '/') {
		repo = repo[:i]
	}
	for _, a := range allowed {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), "/")
		if a != "" && (reg == a || repo == a || strings.HasPrefix(repo, a+"/")) {
			return true
		}
	}
	return false
}

// AnyRegistry: the list allows images from any registry ("*").
func AnyRegistry(allowed []string) bool {
	for _, a := range allowed {
		if strings.TrimSpace(a) == "*" {
			return true
		}
	}
	return false
}
