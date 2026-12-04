// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Gin-G/public-pool-src/engine/hub/limits"
)

// timeoutsView is the Session timeouts section of a Limits tab (ADR-0033):
// what is set at this scope, and what applies.
type timeoutsView struct {
	Set       limits.Timeouts         // what's set here (nil: not set)
	Effective limits.EffectiveTimeout // what applies to a launch (sites only)
	Default   limits.TimeoutDefaults  // the hub chart's
	Pool      limits.Timeouts         // the pool's (sites only)
	// Caps: the site's chart caps; 0: none.
	IdleCap, MaxLifetimeCap time.Duration
}

// from names where a value comes from, for people.
func from(src string) string {
	switch src {
	case "site":
		return "set for this site"
	case "pool":
		return "the pool's default"
	case "hub":
		return "the hub's built-in default"
	case "site cap":
		return "this site's own cap (its chart)"
	}
	return src
}

// setTimeouts saves the pool's default timeouts (operators) or a site's
// own (its admins and operators).
func (c *Console) setTimeouts(pool bool) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		site, to := "", "/?tab=limits"
		if !pool {
			site = r.PathValue("name")
			to = back(r, "/sites/"+url.PathEscape(site)+"?tab=limits")
			if !s.Roles.MayManageSite(site) {
				c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
				return
			}
		}
		idle, err1 := limits.ParseTimeout(r.FormValue("idle"))
		life, err2 := limits.ParseTimeout(r.FormValue("max_lifetime"))
		err := errors.Join(err1, err2)
		if err == nil {
			err = c.cfg.Limits.SetTimeouts(r.Context(), s.Sub, site, limits.Timeouts{Idle: idle, MaxLifetime: life})
		}
		var ve limits.ValidationError
		switch {
		case errors.As(err1, &ve), errors.As(err2, &ve), errors.As(err, &ve):
			http.Redirect(w, r, withError(to, ve.Msg), http.StatusSeeOther)
		case err != nil:
			c.internal(w, "setTimeouts", err)
		default:
			http.Redirect(w, r, withFlash(to, "Session timeouts saved. They apply to sessions launched from now on."), http.StatusSeeOther)
		}
	}
}
