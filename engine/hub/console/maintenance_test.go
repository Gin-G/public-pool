// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMaintenancePages(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	ann := e.signIn("ann-sub", "ann@uni.example", time.Minute)
	bob := e.signIn("bob-sub", "bob@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")

	if body := ann.get("/sites/alpha?tab=maintenance").Body.String(); !strings.Contains(body, "Schedule maintenance") || !strings.Contains(body, "Leave the pool") {
		t.Fatal("the site's Maintenance tab has the schedule and leave forms")
	}

	// A site admin cordons their site an hour from now: everyone who may
	// launch there sees it on every page; others don't.
	w := ann.post("/sites/alpha/maintenance", url.Values{"message": {"Cluster upgrade"}, "action": {"cordon"}, "starts_in": {"60"}, "duration": {"30"}})
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Fatalf("schedule: %d %s", w.Code, loc)
	}
	if body := ann.get("/my").Body.String(); !strings.Contains(body, "Maintenance at alpha") || !strings.Contains(body, "Cluster upgrade") {
		t.Fatal("the banner shows on the site admin's pages")
	}
	if body := op.get("/").Body.String(); !strings.Contains(body, "Cluster upgrade") {
		t.Fatal("operators see every site's windows")
	}
	if body := bob.get("/my").Body.String(); strings.Contains(body, "Cluster upgrade") {
		t.Fatal("someone with no access to alpha sees its window")
	}

	// bob can't schedule at alpha or post a pool notice.
	if w := bob.post("/sites/alpha/maintenance", url.Values{"message": {"x"}, "action": {"notice"}}); w.Code != 404 {
		t.Fatalf("bob scheduled at alpha: %d", w.Code)
	}
	if w := ann.post("/maintenance", url.Values{"message": {"x"}}); w.Code != 403 {
		t.Fatalf("a site admin posted a pool notice: %d", w.Code)
	}

	// Operators post pool-wide notices; everyone signed in sees them.
	w = op.post("/maintenance", url.Values{"message": {"Hub upgrade at noon"}, "starts_in": {"0"}})
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Fatalf("pool notice: %s", loc)
	}
	if body := bob.get("/my").Body.String(); !strings.Contains(body, "Hub upgrade at noon") {
		t.Fatal("the pool notice shows to everyone")
	}
	tab := op.get("/?tab=maintenance").Body.String()
	if !strings.Contains(tab, "whole pool") || !strings.Contains(tab, `href="/sites/alpha?tab=maintenance"`) {
		t.Fatal("the operator's Maintenance tab lists every window")
	}

	// Removing needs the site's name typed; then the site has left.
	if loc := ann.post("/sites/alpha/remove", url.Values{"confirm": {"nope"}}).Header().Get("Location"); !strings.Contains(loc, "error=") {
		t.Fatalf("remove without confirming: %s", loc)
	}
	if loc := ann.post("/sites/alpha/remove", url.Values{"confirm": {"alpha"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/my") {
		t.Fatalf("remove: %s", loc)
	}
	if body := op.get("/sites/alpha?tab=maintenance").Body.String(); !strings.Contains(body, "has left the pool") || !strings.Contains(body, "Delete alpha") {
		t.Fatal("operators can delete a site that left")
	}
	if w := ann.post("/sites/alpha/delete", url.Values{"confirm": {"alpha"}}); w.Code != 403 {
		t.Fatalf("a site admin deleted: %d", w.Code)
	}
	if loc := op.post("/sites/alpha/delete", url.Values{"confirm": {"alpha"}}).Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Fatalf("delete: %s", loc)
	}
}

func TestWindowForm(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	r := formRequest(url.Values{"message": {"m"}, "starts_at": {"2026-11-21T08:30"}, "duration": {"90"}})
	in, err := windowForm(r, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 21, 8, 30, 0, 0, time.UTC); !in.StartsAt.Equal(want) || in.EndsAt == nil || !in.EndsAt.Equal(want.Add(90*time.Minute)) {
		t.Fatalf("got %+v", in)
	}
	in, err = windowForm(formRequest(url.Values{"message": {"m"}, "starts_in": {"0"}}), now)
	if err != nil || !in.StartsAt.IsZero() || in.EndsAt != nil || in.Action != "notice" {
		t.Fatalf("now, open-ended: %+v %v", in, err)
	}
	if _, err := windowForm(formRequest(url.Values{"starts_in": {"-5"}}), now); err == nil {
		t.Fatal("negative start accepted")
	}
}

func formRequest(form url.Values) *http.Request {
	r := httptest.NewRequest("POST", "https://pool.test/x", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}
