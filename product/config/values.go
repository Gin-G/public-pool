// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package config reads the product's part of the chart values (publicPool.*).
// Same files, same overlay rules as engine/config. Defaults mirror
// charts/public-pool/values.yaml; values_test.go fails if they drift.
package config

import (
	"fmt"
	"os"

	"sigs.k8s.io/yaml"
)

type Values struct {
	PublicPool PublicPool `json:"publicPool"`
}

type PublicPool struct {
	IdentityMapping IdentityMapping `json:"identityMapping"`
	Sessions        Sessions        `json:"sessions"`
}

// Sessions: the kinds of session this site's cluster runs (ADR-0016), and
// the registries template images may come from (ADR-0019). Which templates
// (images) run comes from the hub's catalog; this is the site's last word.
type Sessions struct {
	Interfaces []string `json:"interfaces"`
	// AllowedRegistries: registries, path prefixes or repositories template
	// images may come from. Empty allows nothing (ADR-0026).
	AllowedRegistries []string `json:"allowedRegistries"`
	// RequireDigest: refuse images pinned only by a tag (ADR-0026); on by
	// default (ADR-0028 §1).
	RequireDigest bool `json:"requireDigest"`
	// ImagePins: the versions this site runs, one per repository, each pinned
	// by digest (ADR-0032). A template image from a pinned repository runs as
	// the pin, whatever digest the hub sends; the hub's console shows where
	// they differ.
	ImagePins []string `json:"imagePins"`
	// PinnedOnly: run only images from repositories in ImagePins, so the hub
	// can choose nothing this site didn't.
	PinnedOnly bool `json:"pinnedOnly"`
	// IdleTimeout and MaxLifetime: this site's caps on how long a session
	// may sit idle and run in all (ADR-0033), as durations ("2h", "7d"). The
	// agent applies the stricter of these and what the hub's order says.
	// Empty: no cap here.
	IdleTimeout string `json:"idleTimeout"`
	MaxLifetime string `json:"maxLifetime"`
	// PodSecurityLevel is always "restricted" (ADR-0026); kept so values
	// files that set it still load. The agent ignores anything else.
	PodSecurityLevel string `json:"podSecurityLevel"`
}

// Image is a pinned image: repository plus tag or digest.
type Image struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// Ref returns repository@digest, else repository:tag.
func (i Image) Ref() string {
	if i.Digest != "" {
		return i.Repository + "@" + i.Digest
	}
	return i.Repository + ":" + i.Tag
}

type IdentityMapping struct {
	Provider       string   `json:"provider"`
	UIDFloor       int64    `json:"uidFloor"`
	AllowSharedUID bool     `json:"allowSharedUID"`
	Static         Static   `json:"static"`
	Allocate       Allocate `json:"allocate"`
}

// DefaultAllocationsConfigMap is used when allocate.configMap is empty (CLI
// mode); the chart always sets it, from the release name.
const DefaultAllocationsConfigMap = "public-pool-identity-allocations"

// Allocate is provider "allocate": a uid per pool subject from a range,
// stored at the site (product/identity/allocate).
type Allocate struct {
	UIDStart int64 `json:"uidStart"`
	UIDEnd   int64 `json:"uidEnd"`
	// ConfigMap holds the allocations; the chart derives it from the release.
	ConfigMap string `json:"configMap"`
}

type Static struct {
	Ref Ref `json:"ref"`
}

// Ref points at a key in a ConfigMap or Secret in the system namespace.
type Ref struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Key  string `json:"key"`
}

// DefaultAllowedRegistries are the repositories of the hub's official
// templates (engine/hub/templates), and the Public Pool images: nothing
// else runs at a site until its admins list it (ADR-0026).
var DefaultAllowedRegistries = []string{
	"quay.io/jupyter",
	"docker.io/codercom/code-server",
	"docker.io/tsl0922/ttyd",
	"ghcr.io/gin-g",
}

func Defaults() Values {
	return Values{PublicPool: PublicPool{
		IdentityMapping: IdentityMapping{
			Provider: "static",
			UIDFloor: 1000,
			Static:   Static{Ref: Ref{Kind: "ConfigMap", Key: "map.yaml"}},
			Allocate: Allocate{UIDStart: 200000, UIDEnd: 299999},
		},
		Sessions: Sessions{
			Interfaces:        []string{"jupyterlab", "terminal", "codeServer", "rstudio"},
			AllowedRegistries: DefaultAllowedRegistries,
			RequireDigest:     true, // ADR-0028 §1
			ImagePins:         []string{},
			PodSecurityLevel:  "restricted",
		},
	}}
}

func Load(files ...string) (Values, error) {
	v := Defaults()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return Values{}, fmt.Errorf("read values %s: %w", f, err)
		}
		if err := yaml.Unmarshal(data, &v); err != nil {
			return Values{}, fmt.Errorf("parse values %s: %w", f, err)
		}
	}
	return v, nil
}
