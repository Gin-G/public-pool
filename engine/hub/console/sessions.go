// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"

	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
)

// statePattern is the session proxy's state: 32 random bytes, base64url.
var statePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// authorizeSession is where the sessions host sends a browser that has no
// cookie for a session (ADR-0023 §1). The person must be signed in here, and
// must be the session's owner, with access to its site still. Then they get a
// one-time code bound to this console login and to the state the proxy set
// in their browser, and go back to the session.
func (c *Console) authorizeSession(w http.ResponseWriter, r *http.Request, s *Session) {
	q := r.URL.Query()
	route, state := q.Get("route"), q.Get("state")
	notYours := func() {
		c.messageLink(w, http.StatusNotFound, "No such session",
			"Either this session doesn't exist, or it isn't yours. Sessions open only for the person who launched them.", "/my", "My sites")
	}
	if c.cfg.Orders == nil || !c.cfg.SessionHosts.Enabled() {
		c.message(w, http.StatusServiceUnavailable, "Sessions can't be opened", "This hub has no sessions host configured.", nil)
		return
	}
	if !workorders.ValidRouteID(route) || !statePattern.MatchString(state) {
		notYours()
		return
	}
	ctx := r.Context()
	rt, err := c.cfg.Orders.RouteByID(ctx, route)
	if errors.Is(err, workorders.ErrNotFound) || (err == nil && rt.Owner != s.Sub) {
		if err == nil {
			_ = store.Audit(ctx, c.store.Pool, s.Sub, "sessions.open-denied", rt.Site, true, map[string]any{"route": route, "reason": "not the owner"})
		}
		notYours()
		return
	}
	if err != nil {
		c.internal(w, "authorizeSession", err)
		return
	}
	if rt.State == workorders.StateStopped || rt.State == workorders.StateFailed {
		c.messageLink(w, http.StatusGone, "Session ended", "This session has stopped.", "/app/", "Your sessions")
		return
	}
	if ok, err := c.access.MayLaunchAt(ctx, s.Sub, rt.Site); err != nil {
		c.internal(w, "authorizeSession", err)
		return
	} else if !ok {
		c.messageLink(w, http.StatusForbidden, "No access to this site", "You no longer have access to the site running this session.", "/my", "My sites")
		return
	}
	code, err := c.cfg.Orders.IssueCode(ctx, route, s.Sub, s.idHash, workorders.HashState(state))
	if err != nil {
		c.internal(w, "authorizeSession", err)
		return
	}
	http.Redirect(w, r, c.cfg.SessionHosts.URL(rt.Site, route)+"_rp/auth?"+url.Values{"code": {code}, "state": {state}}.Encode(), http.StatusSeeOther)
}

// sessionAuthorizePath is tunnel.AuthorizePath; kept in one place.
const sessionAuthorizePath = tunnel.AuthorizePath
