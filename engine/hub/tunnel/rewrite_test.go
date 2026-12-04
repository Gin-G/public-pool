// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrefixRewrites(t *testing.T) {
	const base, host = "/s/abc/", "pool-sessions.example.org"
	for loc, want := range map[string]string{
		"/x":                                     "/s/abc/x",
		"/":                                      "/s/abc/",
		"/s/abc/x":                               "",
		"https://pool-sessions.example.org/":     "/s/abc/",
		"http://POOL-sessions.example.org/a?b=1": "/s/abc/a?b=1",
		"https://pool-sessions.example.org/s/abc/x": "",
		"https://elsewhere.example/x":               "",
		"//evil.example/x":                          "",
		"relative/x":                                "",
	} {
		if got := prefixLocation(loc, base, host); got != want {
			t.Errorf("%q: %q, want %q", loc, got, want)
		}
	}
	// Stripped (code-server, RStudio): paths outside the prefix move under it.
	for in, want := range map[string]string{
		"a=1; path=/; HttpOnly":   "a=1; Path=/s/abc/; HttpOnly",
		"a=1":                     "a=1; Path=/s/abc/",
		"a=1; Path=/p/x":          "a=1; Path=/s/abc/p/x",
		"a=1; Path=/s/abc/inner":  "a=1; Path=/s/abc/inner",
		"a=1; Secure; PATH=bogus": "a=1; Secure; Path=/s/abc/",
		// Never for sibling hosts.
		"a=1; Domain=example.org; Path=/": "a=1; Path=/s/abc/",
		"a=1; domain=.example.org":        "a=1; Path=/s/abc/",
		"a=1; Path=/; Path=/x":            "a=1; Path=/s/abc/",
	} {
		if got, ok := scopeCookie(in, base, true); got != want || !ok {
			t.Errorf("stripped %q: %q, want %q", in, got, want)
		}
	}
	// Not stripped (JupyterLab, ttyd): already under the prefix, or the prefix.
	for in, want := range map[string]string{
		"_xsrf=1; Path=/s/abc/":                  "_xsrf=1; Path=/s/abc/",
		"a=1; Path=/":                            "a=1; Path=/s/abc/",
		"a=1; Path=/s/other/":                    "a=1; Path=/s/abc/",
		"a=1":                                    "a=1; Path=/s/abc/",
		"a=1; Domain=pool-sessions.example.org":  "a=1; Path=/s/abc/",
		"a=1; Path=/s/abc; SameSite=Lax; Secure": "a=1; Path=/s/abc; SameSite=Lax; Secure",
	} {
		if got, ok := scopeCookie(in, base, false); got != want || !ok {
			t.Errorf("not stripped %q: %q, want %q", in, got, want)
		}
	}
	// Cookies that would shadow the hub's own are dropped, in either mode.
	for _, in := range []string{"__Secure-rp_s_other=x; Path=/s/other/", "__secure-RP_st_abc=x", "__Host-x=1; Path=/; Secure", " __Secure-rp_s_abc=forged"} {
		for _, strip := range []bool{true, false} {
			if got, ok := scopeCookie(in, base, strip); ok {
				t.Errorf("%q (strip %v) kept as %q", in, strip, got)
			}
		}
	}
}

func TestConfineResponse(t *testing.T) {
	h := http.Header{}
	h.Set("Service-Worker-Allowed", "/")
	h.Set("Clear-Site-Data", `"cookies"`)
	h.Add("Set-Cookie", "a=1; Path=/")
	h.Add("Set-Cookie", "__Secure-rp_s_zzz=forged; Path=/s/zzz/")
	h.Add("Set-Cookie", "b=2; Domain =example.org; Path\t=/")
	h.Set("Content-Type", "text/html")
	confineResponse(h, "/s/abc/", false)
	if h.Get("Service-Worker-Allowed") != "" || h.Get("Clear-Site-Data") != "" {
		t.Fatalf("headers kept: %v", h)
	}
	if cs := h.Values("Set-Cookie"); len(cs) != 2 || cs[0] != "a=1; Path=/s/abc/" || cs[1] != "b=2; Path=/s/abc/" {
		t.Fatalf("cookies: %q", cs)
	}
	if h.Get("Content-Type") != "text/html" {
		t.Fatal("other headers must pass")
	}
}

func TestSameOrigin(t *testing.T) {
	h := &SessionHandler{Hosts: Hosts{Host: "pool-sessions.example.org"}}
	for origin, want := range map[string]bool{
		"":                                       true, // not a browser's cross-origin request
		"https://pool-sessions.example.org":      true,
		"https://POOL-SESSIONS.example.org:443":  true,
		"http://pool-sessions.example.org":       false,
		"https://pool.example.org":               false, // a sibling: same-site, other origin
		"https://evil.example":                   false,
		"null":                                   false,
		"https://pool-sessions.example.org.evil": false,
	} {
		r := httptest.NewRequest(http.MethodPost, "https://pool-sessions.example.org/s/abc/x", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if got := h.sameOrigin(r); got != want {
			t.Errorf("%q: %v, want %v", origin, got, want)
		}
	}
}

// ADR-0027 §3: browsers stay on HTTPS.
func TestHTTPSOnly(t *testing.T) {
	known := func(h string) bool { return h == "pool.example.org" || h == "pool-sessions.example.org" }
	h := HTTPSOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }), known)
	do := func(method, host, target, proto string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		r.Host = host
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do("GET", "pool.example.org", "/my?x=1", "http"); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://pool.example.org/my?x=1" {
		t.Fatalf("plain page load: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := do("GET", "evil.example", "/", "http"); w.Code != http.StatusForbidden {
		t.Fatalf("plain, another host: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := do("POST", "pool.example.org", "/auth/logout", "http"); w.Code != http.StatusForbidden {
		t.Fatalf("plain post: %d", w.Code)
	}
	if w := do("GET", "pool-sessions.example.org", "/s/x/", "https"); w.Code != 200 || w.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("https: %d %v", w.Code, w.Header())
	}
	if w := do("GET", "pool.example.org", "/healthz", ""); w.Code != 200 {
		t.Fatalf("in-cluster: %d", w.Code)
	}
}

// ADR-0029: per-site sessions hosts, and an Origin from another site's host
// is another origin.
func TestPerSiteHosts(t *testing.T) {
	h, err := ParseHosts("Pool-Sessions-{site}.Example.org")
	if err != nil || !h.PerSite() || h.MaxSiteName() != 63-len("pool-sessions-") {
		t.Fatalf("parse: %+v %v", h, err)
	}
	if got := h.URL("alpha", "abc"); got != "https://pool-sessions-alpha.example.org/s/abc/" {
		t.Fatalf("URL: %s", got)
	}
	for host, want := range map[string]string{
		"pool-sessions-alpha.example.org":      "alpha",
		"POOL-SESSIONS-ALPHA.example.org:443":  "alpha",
		"pool-sessions-a-b.example.org":        "a-b",
		"pool-sessions-.example.org":           "!",
		"pool-sessions--x.example.org":         "!",
		"pool-sessions-x.y.example.org":        "!",
		"pool.example.org":                     "!",
		"pool-sessions-x.example.org.evil":     "!",
		"pool-sessions-alpha.example.org.evil": "!",
		"xpool-sessions-x.example.org":         "!",
	} {
		site, ok := h.Site(host)
		if (want == "!") == ok || (ok && site != want) {
			t.Errorf("Site(%q) = %q %v, want %q", host, site, ok, want)
		}
	}
	for _, bad := range []string{"{site}", "pool-sessions-{site}", "x.{site}.example.org", "{site}{site}.example.org", "pool-{site}/x.example.org", "pool sessions.example.org", ""} {
		if _, err := ParseHosts(bad); err == nil {
			t.Errorf("ParseHosts(%q) accepted", bad)
		}
	}
	if one, err := ParseHosts("pool-sessions.example.org"); err != nil || one.PerSite() || one.URL("any", "r") != "https://pool-sessions.example.org/s/r/" {
		t.Fatalf("one host: %+v %v", one, err)
	}

	s := &SessionHandler{Hosts: h}
	for origin, want := range map[string]bool{
		"https://pool-sessions-alpha.example.org": true,
		"https://pool-sessions-other.example.org": false, // another site's sessions
		"https://pool.example.org":                false,
	} {
		r := httptest.NewRequest(http.MethodPost, "https://pool-sessions-alpha.example.org/s/abc/x", nil)
		r.Header.Set("Origin", origin)
		if got := s.sameOrigin(r); got != want {
			t.Errorf("origin %q: %v, want %v", origin, got, want)
		}
	}
}
