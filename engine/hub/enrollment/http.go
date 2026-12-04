// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package enrollment

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// AgentAPI serves the enrollment operations on the agent listener.
type AgentAPI struct {
	Svc *Service
	// BaseURLs are the agent-listener URLs a proof's htu may name (the public
	// agent URL, plus any in-cluster alias).
	BaseURLs []string
	// TrustForwardedFor: take the client IP from the last X-Forwarded-For
	// entry, the one appended by the ingress controller in front of the hub.
	// Earlier entries are client-supplied and never trusted.
	TrustForwardedFor bool
	// JoinBurst and JoinEvery limit device-code requests per source IP. Zero means 5 and 6s.
	JoinBurst int
	JoinEvery time.Duration
	Log       *slog.Logger

	mu       sync.Mutex
	limiters map[string]*rate.Limiter
}

// Register adds the routes to mux.
func (a *AgentAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+api.BasePath+"/device-enrollments", a.startDevice)
	mux.HandleFunc("GET "+api.BasePath+"/device-enrollments/{id}", a.deviceStatus)
	mux.HandleFunc("GET "+api.BasePath+"/enrollments/{id}", a.enrollmentStatus)
	mux.HandleFunc("POST "+api.BasePath+"/local-enrollments", a.requestLocal)
	mux.HandleFunc("POST "+api.BasePath+"/sites/{site}/key:rotate", a.rotateKey)
}

const maxBody = 64 << 10

// proofReplayWindow covers the proof's ±MaxSkew validity.
const proofReplayWindow = 3 * proof.MaxSkew

// startDevice is startDeviceEnrollment: anonymous, but signed by the key it
// registers, and rate-limited per source address. The code it returns does
// nothing until an invited person confirms it in the console (ADR-0014).
func (a *AgentAPI) startDevice(w http.ResponseWriter, r *http.Request) {
	ip := a.clientIP(r)
	if !a.allow(SourceNet(ip)) {
		writeProblem(w, http.StatusTooManyRequests, "Too many requests", "slow down and retry later", "RateLimited")
		return
	}
	v, ok := a.verify(w, r)
	if !ok {
		return
	}
	var req api.DeviceEnrollmentRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		writeProblem(w, http.StatusBadRequest, "Malformed request", "body is not a valid DeviceEnrollmentRequest", "BadRequest")
		return
	}
	tp, err := PublicKeyThumbprint(req.PublicKey)
	if err != nil || tp != v.Thumbprint {
		writeProblem(w, http.StatusBadRequest, "Key mismatch", "publicKey must be the key that signed the DPoP proof", "KeyMismatch")
		return
	}
	d, err := a.Svc.StartDevice(r.Context(), req, tp, ip)
	var ve ValidationError
	switch {
	case errors.As(err, &ve):
		writeProblem(w, http.StatusBadRequest, "Invalid request", ve.Msg, "BadRequest")
		return
	case errors.Is(err, ErrBusyHere):
		writeProblem(w, http.StatusTooManyRequests, "Too many requests", err.Error(), "RateLimited")
		return
	case errors.Is(err, ErrBusy):
		writeProblem(w, http.StatusServiceUnavailable, "Busy", err.Error(), "Busy")
		return
	case err != nil:
		a.Log.Error("startDeviceEnrollment", "err", err)
		writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
		return
	}
	a.Log.Info("device code issued", "site", req.SiteName, "device", d.ID, "fingerprint", tp, "source", ip)
	writeJSON(w, http.StatusCreated, d)
}

// requestLocal is requestLocalEnrollment (ADR-0015): the hub's own cluster
// asks to join without an invitation. Signed by the key whose fingerprint the
// hub can see in the mounted local-site Secret; anyone else gets 404.
func (a *AgentAPI) requestLocal(w http.ResponseWriter, r *http.Request) {
	ip := a.clientIP(r)
	if !a.allow(SourceNet(ip)) {
		writeProblem(w, http.StatusTooManyRequests, "Too many requests", "slow down and retry later", "RateLimited")
		return
	}
	v, ok := a.verify(w, r)
	if !ok {
		return
	}
	var req api.DeviceEnrollmentRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		writeProblem(w, http.StatusBadRequest, "Malformed request", "body is not a valid DeviceEnrollmentRequest", "BadRequest")
		return
	}
	tp, err := PublicKeyThumbprint(req.PublicKey)
	if err != nil || tp != v.Thumbprint {
		writeProblem(w, http.StatusBadRequest, "Key mismatch", "publicKey must be the key that signed the DPoP proof", "KeyMismatch")
		return
	}
	q, err := a.Svc.RequestLocal(r.Context(), req, tp, ip)
	switch {
	case errors.Is(err, ErrNotFound):
		writeProblem(w, http.StatusNotFound, "Not found", "", "NotFound")
		return
	case errors.Is(err, ErrLocalNotReady):
		writeProblem(w, http.StatusConflict, "Not ready", err.Error(), "LocalNotReady")
		return
	case err != nil:
		a.Log.Error("requestLocalEnrollment", "err", err)
		writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
		return
	}
	a.Log.Info("local join request", "site", q.SiteName, "enrollment", q.ID, "fingerprint", tp)
	writeJSON(w, http.StatusAccepted, api.Enrollment{ID: q.ID, SiteName: q.SiteName, State: q.State,
		PublicKeyFingerprint: q.Thumbprint, RequestedAt: q.RequestedAt, DecidedAt: q.DecidedAt})
}

func (a *AgentAPI) deviceStatus(w http.ResponseWriter, r *http.Request) {
	v, ok := a.verify(w, r)
	if !ok {
		return
	}
	d, err := a.Svc.DeviceStatus(r.Context(), r.PathValue("id"), v.Thumbprint)
	if errors.Is(err, ErrNotFound) {
		writeProblem(w, http.StatusNotFound, "Not found", "", "NotFound")
		return
	}
	if err != nil {
		a.Log.Error("getDeviceEnrollment", "err", err)
		writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (a *AgentAPI) enrollmentStatus(w http.ResponseWriter, r *http.Request) {
	v, ok := a.verify(w, r)
	if !ok {
		return
	}
	e, err := a.Svc.Status(r.Context(), r.PathValue("id"), v.Thumbprint)
	if errors.Is(err, ErrNotFound) {
		writeProblem(w, http.StatusNotFound, "Not found", "", "NotFound")
		return
	}
	if err != nil {
		a.Log.Error("getEnrollmentStatus", "err", err)
		writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// SiteFromProof authenticates a request from an enrolled site's agent: a
// valid DPoP proof signed by the key of the active site named site. On
// failure it has written the response (401/404) and returns false.
func (a *AgentAPI) SiteFromProof(w http.ResponseWriter, r *http.Request, site string) bool {
	v, ok := a.verify(w, r)
	if !ok {
		return false
	}
	_, ok = a.siteKey(w, r, site, v)
	return ok
}

// siteKey checks v was signed by site's current key, or its previous key
// within the rotation overlap, and says which ("current" or "previous").
func (a *AgentAPI) siteKey(w http.ResponseWriter, r *http.Request, site string, v *proof.Verified) (string, bool) {
	var thumb, prev, state string
	var prevUntil *time.Time
	err := a.Svc.Store.Pool.QueryRow(r.Context(), "SELECT thumbprint, previous_thumbprint, previous_until, state FROM engine.sites WHERE name = $1", site).
		Scan(&thumb, &prev, &prevUntil, &state)
	if err == nil && state == "active" {
		if subtle.ConstantTimeCompare([]byte(thumb), []byte(v.Thumbprint)) == 1 {
			return "current", true
		}
		if prev != "" && prevUntil != nil && a.Svc.now().Before(*prevUntil) && subtle.ConstantTimeCompare([]byte(prev), []byte(v.Thumbprint)) == 1 {
			return "previous", true
		}
	}
	writeProblem(w, http.StatusNotFound, "Not found", "", "NotFound")
	return "", false
}

// NewKeyHeader carries a second DPoP proof, signed by the key a site rotates
// to, over the same request (ADR-0023 §4).
const NewKeyHeader = "DPoP-New-Key"

// rotateKey: an agent whose key rotated in OpenBao registers the new
// version. The request is signed by its current key (DPoP) and by the new
// one (DPoP-New-Key), proving it holds both.
func (a *AgentAPI) rotateKey(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	v, ok := a.verify(w, r)
	if !ok {
		return
	}
	if which, ok := a.siteKey(w, r, site, v); !ok {
		return
	} else if which != "current" {
		writeProblem(w, http.StatusConflict, "Rotate from the current key", "", "NotCurrentKey")
		return
	}
	nr := r.Clone(r.Context())
	nr.Header = http.Header{}
	for _, v := range r.Header.Values(NewKeyHeader) {
		nr.Header.Add(proof.Header, v)
	}
	nv, err := proof.Verify(nr, a.BaseURLs, a.Svc.now())
	if err != nil || nv.Thumbprint == v.Thumbprint {
		writeProblem(w, http.StatusUnauthorized, "Invalid proof", "a second proof signed by the new key is required", "InvalidNewKeyProof")
		return
	}
	if err := a.Svc.Store.UseJTI(r.Context(), nv.Claims.JTI, a.Svc.now(), proofReplayWindow); err != nil {
		writeProblem(w, http.StatusUnauthorized, "Invalid proof", "proof was already used", "ProofReplayed")
		return
	}
	switch err := a.Svc.RotateSiteKey(r.Context(), site, v.Thumbprint, nv.Key); {
	case errors.Is(err, ErrNotFound):
		writeProblem(w, http.StatusConflict, "The site's key changed meanwhile", "", "Conflict")
	case err != nil:
		a.Log.Error("rotateKey", "err", err)
		writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
	default:
		a.Log.Info("site key rotated", "site", site, "to", nv.Thumbprint)
		writeJSON(w, http.StatusOK, map[string]string{"publicKeyFingerprint": nv.Thumbprint})
	}
}

// verify checks the DPoP proof and burns its JTI.
func (a *AgentAPI) verify(w http.ResponseWriter, r *http.Request) (*proof.Verified, bool) {
	now := a.Svc.now()
	v, err := proof.Verify(r, a.BaseURLs, now)
	if err != nil {
		a.Log.Info("rejected proof", "path", r.URL.Path, "err", err, "source", a.clientIP(r))
		writeProblem(w, http.StatusUnauthorized, "Invalid proof", "a valid DPoP proof signed by the agent key is required", "InvalidProof")
		return nil, false
	}
	if err := a.Svc.Store.UseJTI(r.Context(), v.Claims.JTI, now, proofReplayWindow); err != nil {
		if errors.Is(err, store.ErrReplay) {
			writeProblem(w, http.StatusUnauthorized, "Invalid proof", "proof was already used", "ProofReplayed")
		} else {
			a.Log.Error("replay cache", "err", err)
			writeProblem(w, http.StatusInternalServerError, "Internal error", "", "Internal")
		}
		return nil, false
	}
	return v, true
}

// maxLimiters bounds how many source networks the limiter tracks.
const maxLimiters = 10000

// allow applies a per-source-network limit to code requests (default: a
// burst of 5, then 1 every 6s); net is SourceNet of the caller. When the
// table is full, networks whose limiter has refilled (idle ones) are
// forgotten; if none are, new networks are refused until some are, so a
// flood can't reset everyone's limits (ADR-0027 §4).
func (a *AgentAPI) allow(net string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	burst, every := a.JoinBurst, a.JoinEvery
	if burst == 0 {
		burst = 5
	}
	if every == 0 {
		every = 6 * time.Second
	}
	if a.limiters == nil {
		a.limiters = map[string]*rate.Limiter{}
	}
	l, ok := a.limiters[net]
	if !ok {
		if len(a.limiters) >= maxLimiters {
			for k, v := range a.limiters {
				if v.Tokens() >= float64(burst) {
					delete(a.limiters, k)
				}
			}
			if len(a.limiters) >= maxLimiters {
				return false
			}
		}
		l = rate.NewLimiter(rate.Every(every), burst)
		a.limiters[net] = l
	}
	return l.Allow()
}

func (a *AgentAPI) clientIP(r *http.Request) string {
	if a.TrustForwardedFor {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, title, detail, reason string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Problem{Title: title, Status: status, Detail: detail, Reason: reason})
}
