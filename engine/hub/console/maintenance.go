// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Gin-G/public-pool-src/engine/hub/mail"
	"github.com/Gin-G/public-pool-src/engine/hub/maintenance"
)

// Maintenance windows, cordon, drain, remove and delete (ADR-0024). Site
// admins use them from their site's Maintenance tab; pool operators from any
// site's, and from the operator console's Maintenance tab for pool-wide
// notices.

func (c *Console) registerMaintenance(mux *http.ServeMux) {
	mux.HandleFunc("POST /maintenance", c.fresh(c.operatorForm, c.scheduleWindow))
	mux.HandleFunc("POST /sites/{name}/maintenance", c.fresh(c.form, c.scheduleWindow))
	mux.HandleFunc("POST /maintenance/{id}/end", c.fresh(c.form, c.endWindow))
	mux.HandleFunc("POST /sites/{name}/remove", c.fresh(c.form, c.removeSite))
	mux.HandleFunc("POST /sites/{name}/delete", c.fresh(c.operatorForm, c.deleteSite))
}

// windowForm reads a window from the form. Times are UTC. The start is
// "starts_at" (a date and time) if given, else "starts_in" minutes from now
// (0 or empty: now). The end is "ends_at" if given, else "duration" minutes
// after the start (empty: until someone ends it).
func windowForm(r *http.Request, now time.Time) (maintenance.NewWindow, error) {
	in := maintenance.NewWindow{Site: r.PathValue("name"), Message: r.FormValue("message"), Action: r.FormValue("action")}
	if in.Action == "" {
		in.Action = maintenance.ActionNotice
	}
	if v := strings.TrimSpace(r.FormValue("starts_at")); v != "" {
		t, err := parseLocal(v)
		if err != nil {
			return in, maintenance.ValidationError{Msg: "Give the start as a date and time (UTC)."}
		}
		in.StartsAt = t
	} else if v := strings.TrimSpace(r.FormValue("starts_in")); v != "" {
		m, err := strconv.Atoi(v)
		if err != nil || m < 0 {
			return in, maintenance.ValidationError{Msg: "Give the start as minutes from now (0 for now)."}
		}
		if m > 0 {
			in.StartsAt = now.Add(time.Duration(m) * time.Minute)
		}
	}
	start := in.StartsAt
	if start.IsZero() {
		start = now
	}
	if v := strings.TrimSpace(r.FormValue("ends_at")); v != "" {
		t, err := parseLocal(v)
		if err != nil {
			return in, maintenance.ValidationError{Msg: "Give the end as a date and time (UTC)."}
		}
		in.EndsAt = &t
	} else if v := strings.TrimSpace(r.FormValue("duration")); v != "" {
		m, err := strconv.Atoi(v)
		if err != nil || m <= 0 {
			return in, maintenance.ValidationError{Msg: "Give how long it lasts in minutes, or leave it empty to end it yourself."}
		}
		t := start.Add(time.Duration(m) * time.Minute)
		in.EndsAt = &t
	}
	return in, nil
}

// parseLocal reads an <input type="datetime-local"> value as UTC.
func parseLocal(v string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, v, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("bad time")
}

func (c *Console) maintenanceError(w http.ResponseWriter, r *http.Request, where string, err error, to string) bool {
	var ve maintenance.ValidationError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ve):
		http.Redirect(w, r, withError(to, ve.Msg), http.StatusSeeOther)
	case errors.Is(err, maintenance.ErrNotFound):
		c.messageLink(w, http.StatusNotFound, "Not found", "Either it doesn't exist, or it isn't yours to change. Nothing was changed.", "/my", "My sites")
	default:
		c.internal(w, where, err)
	}
	return true
}

func (c *Console) scheduleWindow(w http.ResponseWriter, r *http.Request, s *Session) {
	to := "/?tab=maintenance"
	if site := r.PathValue("name"); site != "" {
		to = "/sites/" + url.PathEscape(site) + "?tab=maintenance"
	}
	to = back(r, to)
	now := time.Now().UTC()
	in, err := windowForm(r, now)
	if c.maintenanceError(w, r, "scheduleWindow", err, to) {
		return
	}
	win, err := c.cfg.Maintenance.Schedule(r.Context(), s.Sub, s.Roles, in)
	if c.maintenanceError(w, r, "scheduleWindow", err, to) {
		return
	}
	msg := "Scheduled. People see it in the hub now"
	// In force yet: judged after saving, since a window that starts "now"
	// starts at the time it was saved, after the form was read.
	started := win.InForce(time.Now().UTC())
	switch {
	case win.Action == maintenance.ActionDrain && started:
		msg = "Draining now: no new sessions, and running sessions are being stopped"
	case win.Action == maintenance.ActionCordon && started:
		msg = "Cordoned now: no new sessions; running sessions keep going"
	}
	if n := c.emailWindow(win); n > 0 {
		msg += fmt.Sprintf("; emailing %d person(s) with sessions running", n)
	}
	http.Redirect(w, r, withFlash(to, msg+"."), http.StatusSeeOther)
}

// emailWindow tells people with live sessions it affects, in the
// background (email is best effort). Returns how many it's sending to.
func (c *Console) emailWindow(win maintenance.Window) int {
	if c.cfg.Mail == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	to, err := c.cfg.Maintenance.AffectedEmails(ctx, win.Site)
	cancel()
	if err != nil {
		c.log.Warn("maintenance email recipients", "err", err)
		return 0
	}
	if len(to) == 0 {
		return 0
	}
	subject, body := c.windowText(win)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		for _, addr := range to {
			if err := c.cfg.Mail.Send(ctx, mail.Message{To: addr, Subject: subject, Body: body}); err != nil {
				c.log.Warn("maintenance email", "window", win.ID, "err", err)
			}
		}
	}()
	return len(to)
}

func (c *Console) windowText(win maintenance.Window) (subject, body string) {
	where := c.cfg.DisplayName
	if win.Site != "" {
		where = win.Site + " (" + c.cfg.DisplayName + ")"
	}
	subject = "Maintenance: " + where + ", " + ts(win.StartsAt)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", win.Message)
	fmt.Fprintf(&b, "Where: %s\nStarts: %s\n", where, ts(win.StartsAt))
	if win.EndsAt != nil {
		fmt.Fprintf(&b, "Ends: %s\n", ts(*win.EndsAt))
	}
	switch win.Action {
	case maintenance.ActionCordon:
		b.WriteString("\nFrom the start, no new sessions can be launched there. Sessions already running keep going.\n")
	case maintenance.ActionDrain:
		b.WriteString("\nAt the start, sessions running there are stopped, and no new ones can be launched until it ends. Save your work before then.\n")
	}
	fmt.Fprintf(&b, "\nYou're getting this because you have a session running. Details: %s/app/\n", c.cfg.PublicURL)
	return subject, b.String()
}

func (c *Console) endWindow(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, "/my")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		c.message(w, http.StatusNotFound, "Not found", "", nil)
		return
	}
	if c.maintenanceError(w, r, "endWindow", c.cfg.Maintenance.End(r.Context(), s.Sub, s.Roles, id), to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Ended. If it cordoned the site, new sessions may start there again."), http.StatusSeeOther)
}

func (c *Console) removeSite(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site)+"?tab=maintenance")
	if strings.TrimSpace(r.FormValue("confirm")) != site {
		http.Redirect(w, r, withError(to, "Type the site's name to confirm. Nothing was changed."), http.StatusSeeOther)
		return
	}
	n, err := c.cfg.Maintenance.Remove(r.Context(), s.Sub, s.Roles, site, r.FormValue("force") == "1")
	if c.maintenanceError(w, r, "removeSite", err, to) {
		return
	}
	msg := site + " has left the pool. Uninstall the Public Pool release from its cluster (helm uninstall) to finish; joining again takes a new invitation."
	if n > 0 {
		msg += fmt.Sprintf(" %d session(s) were marked stopped; uninstalling removes them from the cluster.", n)
	}
	if !s.Operator {
		http.Redirect(w, r, withFlash("/my", msg), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, withFlash("/sites/"+url.PathEscape(site), msg), http.StatusSeeOther)
}

func (c *Console) deleteSite(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site))
	if strings.TrimSpace(r.FormValue("confirm")) != site {
		http.Redirect(w, r, withError(to, "Type the site's name to confirm. Nothing was changed."), http.StatusSeeOther)
		return
	}
	if c.maintenanceError(w, r, "deleteSite", c.cfg.Maintenance.Delete(r.Context(), s.Sub, s.Roles, site), to) {
		return
	}
	http.Redirect(w, r, withFlash("/", "Deleted "+site+". The audit log keeps its history; the name is free again."), http.StatusSeeOther)
}

// notices are the windows the layout shows s on every page.
func (c *Console) notices(s *Session) []maintenance.Window {
	if s == nil || c.cfg.Maintenance == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sites := append(append([]string{}, s.Roles.LaunchSites()...), s.Roles.AdminSites...)
	ws, err := c.cfg.Maintenance.Notices(ctx, sites, s.Operator)
	if err != nil {
		c.log.Warn("maintenance notices", "err", err)
		return nil
	}
	return ws
}
