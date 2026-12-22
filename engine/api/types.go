// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package api holds the wire types of the engine API (openapi.yaml) that the
// hub and the agent share, so the agent never links hub code.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package api

import (
	"encoding/json"
	"regexp"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// BasePath is where engine operations are served on each listener.
const BasePath = "/engine/v1"

// SiteNamePattern is openapi.yaml SiteName: an RFC 1123 DNS label.
var SiteNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func ValidSiteName(s string) bool { return SiteNamePattern.MatchString(s) }

// DeviceEnrollmentRequest is the body of startDeviceEnrollment (ADR-0014):
// a cluster asks for a short code that an invited person confirms in the hub
// console. The request carries a DPoP proof signed by the key in PublicKey.
// It creates nothing an operator sees until that person confirms it.
type DeviceEnrollmentRequest struct {
	SiteName          string          `json:"siteName"`
	PublicKey         jose.JSONWebKey `json:"publicKey"`
	AgentVersion      string          `json:"agentVersion,omitempty"`
	KubernetesVersion string          `json:"kubernetesVersion,omitempty"`
	// ClusterID is the kube-system namespace UID, shown to the person
	// confirming so they can check it is their cluster.
	ClusterID        string            `json:"clusterId,omitempty"`
	PreflightSummary *PreflightSummary `json:"preflightSummary,omitempty"`
}

// Device enrollment states.
const (
	DeviceWaiting   = "waiting"   // code issued, nobody has confirmed it yet
	DeviceConfirmed = "confirmed" // an invited person confirmed it; Enrollment is set
	DeviceExpired   = "expired"   // ask for a new code (same key)
)

// DeviceEnrollment is returned by startDeviceEnrollment and getDeviceEnrollment.
// UserCode is only returned by start.
type DeviceEnrollment struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	UserCode string `json:"userCode,omitempty"`
	// VerificationURI is the console page where the code is entered.
	VerificationURI string    `json:"verificationUri"`
	ExpiresAt       time.Time `json:"expiresAt"`
	// Interval is how often (seconds) the agent may poll.
	Interval int `json:"interval"`
	// RecoveryKeyFingerprint is the pool's offline recovery key (ADR-0012),
	// pinned by the agent unless engine.site.hubTrust sets it.
	RecoveryKeyFingerprint string      `json:"recoveryKeyFingerprint,omitempty"`
	Enrollment             *Enrollment `json:"enrollment,omitempty"`
}

// PreflightSummary carries check IDs and reason codes only; messages stay at the site.
type PreflightSummary struct {
	ObservedAt time.Time        `json:"observedAt"`
	Phase      string           `json:"phase"`
	Checks     []PreflightCheck `json:"checks"`
}

type PreflightCheck struct {
	ID     string `json:"id"`
	Result string `json:"result"` // pass | warn | fail | skipped
	Reason string `json:"reason,omitempty"`
}

// Enrollment states.
const (
	StatePending  = "pending"
	StateApproved = "approved"
	StateRejected = "rejected"
	StateExpired  = "expired"
)

type Enrollment struct {
	ID                   string          `json:"id"`
	SiteName             string          `json:"siteName"`
	State                string          `json:"state"`
	PublicKeyFingerprint string          `json:"publicKeyFingerprint"`
	RequestedAt          time.Time       `json:"requestedAt"`
	DecidedAt            *time.Time      `json:"decidedAt,omitempty"`
	Credential           *SiteCredential `json:"credential,omitempty"`
}

// SiteCredential is not a bearer secret: it confirms the registered public
// key is active for the site. HubKeys are the hub's work-order signing keys,
// which the agent pins (ADR-0023 §3); later keys must be endorsed by these.
type SiteCredential struct {
	SiteID  string            `json:"siteId"`
	HubKeys []jose.JSONWebKey `json:"hubKeys,omitempty"`
}

// WorkOrder is an intent-only order for one site (ADR-0016). Payload is
// defined by the order's type (e.g. session.v1); the site renders what runs.
type WorkOrder struct {
	ID      string          `json:"id"`
	Site    string          `json:"site"`
	Type    string          `json:"type"`
	Owner   string          `json:"owner"`
	Payload json.RawMessage `json:"payload"`
	RouteID string          `json:"routeId,omitempty"`
	Stops   string          `json:"stops,omitempty"`
	State   string          `json:"state"`
	// Signed is the hub-signed order (orderjws). The agent verifies it and
	// acts only on its claims, never on the fields above (ADR-0023 §3).
	Signed string `json:"signed,omitempty"`
	// Claims: for a launch, the owner's login claims the site asked for
	// (engine.site.policy.requiredClaims), read by the agent from the ID
	// token it verified itself. Site-local; never sent or received.
	Claims map[string]string `json:"-"`
}

// WorkOrderStatus is what a site reports about an order.
type WorkOrderStatus struct {
	State   string          `json:"state"` // running, stopped, failed
	Reason  string          `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
	// StripPrefix (running session.v1): the session expects requests
	// without its /s/<route> path prefix (ADR-0018). Otherwise it is served
	// under that prefix and requests keep it.
	StripPrefix bool `json:"stripPrefix,omitempty"`
}

// Problem is an RFC 9457 problem document.
type Problem struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// HubKeyTrust is what a site reports, in its offer, about its trust in the
// hub's signing keys (ADR-0031): the keys it accepts orders from, so the hub
// signs that site's orders with one of them, and those still in their
// announcement window, so the hub's console can show announcements its own
// key store didn't make.
type HubKeyTrust struct {
	Trusted []string        `json:"trusted"`
	Pending []PendingHubKey `json:"pending"`
}

// PendingHubKey is a hub key in its announcement window at a site: first
// seen at Since, accepted from TrustedFrom.
type PendingHubKey struct {
	Kid         string    `json:"kid"`
	Since       time.Time `json:"since"`
	TrustedFrom time.Time `json:"trustedFrom"`
}

// EndedSession is a session a site ended on its own (its idle timeout), or
// found ended (its wall time, or its interface exited), and the status the
// site reports for its order (ADR-0033).
type EndedSession struct {
	OrderID string
	Status  WorkOrderStatus
}
