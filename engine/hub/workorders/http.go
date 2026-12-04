// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package workorders

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
)

// SiteAuth authenticates an agent request for one site (enrollment.AgentAPI.SiteFromProof).
type SiteAuth func(w http.ResponseWriter, r *http.Request, site string) bool

// AgentAPI serves publishOffer, pullWorkOrders and reportWorkOrderStatus on
// the agent listener. Every call is DPoP-signed by the site's key.
type AgentAPI struct {
	Svc  *Service
	Auth SiteAuth
	Log  *slog.Logger

	mu       sync.Mutex
	keySet   *orderjws.KeySet
	keySetAt time.Time
}

func (a *AgentAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("PUT "+api.BasePath+"/sites/{site}/offer", a.publishOffer)
	mux.HandleFunc("POST "+api.BasePath+"/sites/{site}/workorders:pull", a.pull)
	mux.HandleFunc("POST "+api.BasePath+"/sites/{site}/workorders/{id}/status", a.report)
	mux.HandleFunc("GET "+api.BasePath+"/sites/{site}/hub-keys", a.hubKeys)
}

// hubKeys serves the hub's signing keys, each endorsed by the one before
// (ADR-0023 §3), so sites follow rotation from the keys they pinned.
func (a *AgentAPI) hubKeys(w http.ResponseWriter, r *http.Request) {
	if !a.Auth(w, r, r.PathValue("site")) {
		return
	}
	set, err := a.KeySet(r.Context())
	if err != nil {
		a.Log.Error("hubKeys", "err", err)
		problem(w, http.StatusServiceUnavailable, "Hub keys unavailable")
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// KeySet is the hub's published key set, cached for a minute, and rebuilt at
// once when the signer has moved to a key the cached set doesn't end with
// (so a site never sees an order signed by a key it can't learn yet).
func (a *AgentAPI) KeySet(ctx context.Context) (orderjws.KeySet, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Svc.Signer == nil {
		return orderjws.KeySet{}, ErrNoSigner
	}
	cur, err := a.Svc.Signer.Current(ctx)
	if err != nil {
		return orderjws.KeySet{}, err
	}
	if a.keySet != nil && time.Since(a.keySetAt) < time.Minute && len(a.keySet.Keys) > 0 &&
		a.keySet.Keys[len(a.keySet.Keys)-1].KeyID == cur.Kid {
		return *a.keySet, nil
	}
	set, err := orderjws.Publish(ctx, a.Svc.Signer)
	if err != nil {
		return orderjws.KeySet{}, err
	}
	a.keySet, a.keySetAt = &set, time.Now()
	return set, nil
}

func (a *AgentAPI) publishOffer(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	if !a.Auth(w, r, site) {
		return
	}
	var raw json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&raw); err != nil {
		problem(w, http.StatusBadRequest, "Malformed offer")
		return
	}
	switch err := a.Svc.PublishOffer(r.Context(), site, raw); {
	case errors.Is(err, ErrBadRequest):
		problem(w, http.StatusBadRequest, "Malformed offer")
	case errors.Is(err, ErrSiteState):
		problem(w, http.StatusConflict, "The site is not active")
	case err != nil:
		a.Log.Error("publishOffer", "err", err)
		problem(w, http.StatusInternalServerError, "Internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *AgentAPI) pull(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	if !a.Auth(w, r, site) {
		return
	}
	orders, err := a.Svc.Pull(r.Context(), site, 20)
	if err != nil {
		a.Log.Error("pullWorkOrders", "err", err)
		problem(w, http.StatusInternalServerError, "Internal error")
		return
	}
	if orders == nil {
		orders = []WorkOrder{}
	}
	writeJSON(w, http.StatusOK, orders)
}

func (a *AgentAPI) report(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	if !a.Auth(w, r, site) {
		return
	}
	var st Status
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&st); err != nil {
		problem(w, http.StatusBadRequest, "Malformed status")
		return
	}
	switch err := a.Svc.Report(r.Context(), site, r.PathValue("id"), st); {
	case errors.Is(err, ErrBadRequest):
		problem(w, http.StatusBadRequest, "Malformed status")
	case errors.Is(err, ErrNotFound):
		problem(w, http.StatusNotFound, "Not found")
	case errors.Is(err, ErrEnded), errors.Is(err, ErrNotDelivered):
		problem(w, http.StatusConflict, err.Error())
	case err != nil:
		a.Log.Error("reportWorkOrderStatus", "err", err)
		problem(w, http.StatusInternalServerError, "Internal error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, title string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Problem{Title: title, Status: status})
}
