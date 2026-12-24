package render

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spy4x/oko/internal/cache"
	"github.com/spy4x/oko/internal/config"
	"github.com/spy4x/oko/internal/gatus"
)

// minimalTemplate exercises every template directive used in production.
const minimalTemplate = `<!DOCTYPE html>
<html>
<head><title>{{ .Title }}</title></head>
<body>
<h1>{{ .Title }}</h1>
<p class="sub">{{ .Subtitle }}</p>
{{ range .Sections }}
<section data-section="{{ .Name }}">
  <h2>{{ .Name }}</h2>
  <span class="counter">{{ .Counter }}</span>
  <span class="uptime">{{ .Uptime }}</span>
  <ul>
  {{ range .Services }}
    <li class="service{{ if .Down }} service--down{{ end }}" data-endpoint="{{ .Endpoint }}">
      <a href="{{ .URL }}">{{ .Icon }} {{ .Name }}</a>
      <p>{{ .Description }}</p>
      <span class="uptime">{{ .Uptime }}</span>
    </li>
  {{ end }}
  </ul>
</section>
{{ end }}
<footer>{{ .Title }} · {{ .Domain }}</footer>
</body>
</html>`

func writeTemplate(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "template.html")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeConfig writes a catalog file and returns its path + a *config.Config
// pointing at it.
func writeConfig(t *testing.T, configJSON string) (*config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if configJSON != "" {
		if err := os.WriteFile(p, []byte(configJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Construct Config directly with the test file path; we don't need
	// env-driven fields like UptimeHosts for handler tests since the
	// gatus client is only constructed in main.go (not exercised here).
	cfg := &config.Config{
		Port:        "8080",
		Domain:      "example.com",
		CacheTTL:    time.Hour,
		UptimeHosts: []string{"uptime-cloud.example.com"},
	}
	cfg.SetConfigPath(p)
	cfg.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return cfg, p
}

// newHandlerForTest builds a handler. statusFn returns the gatus map for
// the requested keys.
func newHandlerForTest(t *testing.T, configJSON string, statusFn func(keys []string) map[string]gatus.Status) (http.Handler, *config.Config) {
	t.Helper()
	templatePath := writeTemplate(t, minimalTemplate)
	cfg, _ := writeConfig(t, configJSON)

	c := cache.New(time.Hour, func(_ context.Context, keys []string) (map[string]gatus.Status, error) {
		if statusFn == nil {
			return map[string]gatus.Status{}, nil
		}
		return statusFn(keys), nil
	})
	t.Cleanup(c.Stop)

	h, err := NewHandler(c, cfg, templatePath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return h, cfg
}

func TestBuildPage_HealthyAndDown(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Audiobooks", "url": "https://books.${DOMAIN}",
	        "endpoint": "home_audiobookshelf", "gatus_host": "uptime-cloud" },
	      { "name": "Auth",      "url": "https://auth.${DOMAIN}",
	        "endpoint": "home_authelia",       "gatus_host": "uptime-cloud" }
	    ]}
	  ]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, func(keys []string) map[string]gatus.Status {
		healthy := true
		down := false
		return map[string]gatus.Status{
			"uptime-cloud|home_audiobookshelf": {Healthy: &healthy, Uptime: ptrF(99.9)},
			"uptime-cloud|home_authelia":       {Healthy: &down, Uptime: ptrF(50.0)},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-endpoint="uptime-cloud|home_audiobookshelf"`) {
		t.Error("expected audiobookshelf service in output")
	}
	if !strings.Contains(body, "service--down") {
		t.Error("expected service--down class for down service")
	}
	if !strings.Contains(body, "99.90%") {
		t.Error("expected formatted uptime 99.90%")
	}
}

func TestBuildPage_UnknownIsHealthy(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Audiobooks", "url": "https://books.${DOMAIN}",
	        "endpoint": "home_audiobookshelf", "gatus_host": "uptime-cloud" }
	    ]}
	  ]
	}`
	// Status map has no entry for the key → unknown → healthy, no red border.
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, `data-endpoint="uptime-cloud|home_audiobookshelf"`) {
		t.Errorf("expected first service in output; body=%s", body)
	}
	if strings.Contains(body, "service--down") {
		t.Error("unknown service should not be flagged down")
	}
}

func TestBuildPage_DomainSubstitution(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Audiobooks", "url": "https://books.${DOMAIN}" }
	    ]}
	  ]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, `href="https://books.example.com"`) {
		t.Errorf("${DOMAIN} not substituted: %s", body)
	}
	if strings.Contains(body, "${DOMAIN}") {
		t.Errorf("unsubstituted placeholder in output: %s", body)
	}
}

func TestBuildPage_TitleFromConfig(t *testing.T) {
	cfgJSON := `{
	  "title": "Service dashboard",
	  "subtitle": "All my stuff",
	  "servers": [{ "name": "Home", "services": [{ "name": "A", "url": "u" }] }]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, "<title>Service dashboard</title>") {
		t.Errorf("expected custom title in <title>; got %s", body)
	}
	if !strings.Contains(body, "<h1>Service dashboard</h1>") {
		t.Errorf("expected custom title in header; got %s", body)
	}
	if !strings.Contains(body, "All my stuff") {
		t.Errorf("expected subtitle; got %s", body)
	}
}

func TestBuildPage_DefaultTitleWhenMissing(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [{ "name": "A", "url": "u" }] }]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, "Service dashboard") {
		t.Errorf("expected default title; got %s", body)
	}
}

func TestBuildPage_SectionCounterAndUptime(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "A", "url": "u1", "endpoint": "home_a", "gatus_host": "uptime-cloud" },
	      { "name": "B", "url": "u2", "endpoint": "home_b", "gatus_host": "uptime-cloud" },
	      { "name": "C", "url": "u3", "endpoint": "home_c", "gatus_host": "uptime-cloud" },
	      { "name": "D", "url": "u4", "endpoint": "home_d", "gatus_host": "uptime-cloud" }
	    ]}
	  ]
	}`
	// The section shows its lowest uptime, the worst number on its cards
	// (issue #24). D has no uptime number, so it does not count.
	h, _ := newHandlerForTest(t, cfgJSON, func(keys []string) map[string]gatus.Status {
		healthy := true
		down := false
		return map[string]gatus.Status{
			"uptime-cloud|home_a": {Healthy: &healthy, Uptime: ptrF(99.0)},
			"uptime-cloud|home_b": {Healthy: &healthy, Uptime: ptrF(95.0)},
			"uptime-cloud|home_c": {Healthy: &down, Uptime: ptrF(83.333)},
			"uptime-cloud|home_d": {Healthy: &healthy},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, "3/4 healthy") {
		t.Errorf("expected counter '3/4 healthy', got body=%s", body)
	}
	if !strings.Contains(body, "83.33% · 30d") {
		t.Errorf("expected the lowest uptime in the section pill, got body=%s", body)
	}
}

func TestBuildPage_HiddenServiceSkipped(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Visible", "url": "u1" },
	      { "name": "Hidden",  "url": "u2", "hidden": true }
	    ]}
	  ]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, "Visible") {
		t.Error("expected Visible in output")
	}
	if strings.Contains(body, "Hidden") {
		t.Error("expected Hidden to be filtered out")
	}
	if !strings.Contains(body, "1/1 healthy") {
		t.Errorf("expected '1/1 healthy' counter, got %s", body)
	}
}

func TestBuildPage_NoGatusServiceAlwaysHealthy(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Plain", "url": "https://example.com" }
	    ]}
	  ]
	}`
	// No endpoint → no lookup, renders as healthy.
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if strings.Contains(body, "service--down") {
		t.Errorf("service without gatus should not be down; got %s", body)
	}
}

func TestBuildPage_EmptyServerSkipped(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Empty", "services": [] },
	    { "name": "Home",  "services": [{ "name": "A", "url": "u" }] }
	  ]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if strings.Contains(body, "<h2>Empty</h2>") {
		t.Errorf("empty server should be skipped; got %s", body)
	}
	if !strings.Contains(body, "<h2>Home</h2>") {
		t.Errorf("Home server should be present; got %s", body)
	}
}

func TestBuildPage_BadConfigReturns500(t *testing.T) {
	h, _ := newHandlerForTest(t, `{"not-a-server": "x"}`, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	// config has no servers → all sections skipped → empty render is
	// fine. To force a 500 we'd need a truly malformed JSON. Test that
	// separately below.
	if w.Code != 200 {
		t.Errorf("expected 200 for empty catalog (just no services), got %d", w.Code)
	}
}

func TestBuildPage_MalformedConfigReturns500(t *testing.T) {
	h, cfg := newHandlerForTest(t, "", nil)
	// Corrupt the file on disk after handler init.
	if err := os.WriteFile(cfg.ConfigPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 500 {
		t.Errorf("expected 500 on malformed JSON, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestBuildPage_HealthzEndpoint(t *testing.T) {
	h, _ := newHandlerForTest(t, "", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != 200 {
		t.Errorf("status=%d", w.Code)
	}
	if w.Body.String() != "ok" {
		t.Errorf("body=%q", w.Body.String())
	}
}

func TestBuildPage_OnlyExactRootMatches(t *testing.T) {
	h, _ := newHandlerForTest(t, "", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/something", nil))
	// /something should NOT hit the root handler.
	if w.Code == 200 && strings.Contains(w.Header().Get("Content-Type"), "html") {
		t.Errorf("/something should not render the dashboard; got status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestBuildPage_RefreshBypass(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [{ "name": "A", "url": "u",
	    "endpoint": "home_a", "gatus_host": "uptime-cloud" }] }]
	}`
	h, _ := newHandlerForTest(t, cfgJSON, func(_ []string) map[string]gatus.Status {
		healthy := true
		return map[string]gatus.Status{"uptime-cloud|home_a": {Healthy: &healthy}}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/?refresh=1", nil))
	if w.Code != 200 {
		t.Errorf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func ptrF(f float64) *float64 { return &f }

func TestUptimeClass_Thresholds(t *testing.T) {
	cases := []struct {
		name string
		pct  float64
		want string
	}{
		{"exact 100", 100.0, "good"},
		{"just under 100", 99.99, "good"},
		{"at 95.0 boundary", 95.0, "good"},
		{"just under 95.0", 94.99, "warn"},
		{"the former lime band", 92.5, "warn"},
		{"at 90.0", 90.0, "warn"},
		{"just under 90.0", 89.99, "warn"},
		{"mid warn", 85.0, "warn"},
		{"at 80.0 boundary", 80.0, "warn"},
		{"just under 80.0", 79.99, "bad"},
		{"zero", 0.0, "bad"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := uptimeClass(&tc.pct)
			if got != tc.want {
				t.Errorf("uptimeClass(%v) = %q, want %q", tc.pct, got, tc.want)
			}
		})
	}
}

func TestUptimeClass_NilReturnsEmpty(t *testing.T) {
	if got := uptimeClass(nil); got != "" {
		t.Errorf("uptimeClass(nil) = %q, want empty string", got)
	}
}

// richerTemplate mirrors the production template enough to exercise the
// uptime pill as an <a> with the color modifier class. Mirrors production
// selectors: .service-uptime.service-uptime--<class> and the section's
// uptime .pill.pill--<class>. Also renders the section counter pill so
// tests can assert on AllGood.
const richerTemplate = `<!DOCTYPE html>
<html>
<body>
{{ range .Sections }}
<section>
  <div>
    <span class="pill {{ if .AllGood }}pill-healthy{{ else }}pill-degraded{{ end }}">
      {{ .Counter }}
    </span>
    <span class="pill{{ with .UptimeClass }} pill--{{ . }}{{ end }}">{{ .Uptime }}</span>
  </div>
  <ul>
  {{ range .Services }}
    <li data-endpoint="{{ .Endpoint }}">
      <a href="{{ .URL }}" class="service-main">{{ .Name }}</a>
      {{ if .Uptime }}
      <a href="{{ .DetailURL }}" target="_blank" rel="noopener noreferrer"
         class="service-uptime service-uptime--{{ .UptimeClass }}"
         title="30-day uptime">{{ .Uptime }} ↗</a>
      {{ end }}
    </li>
  {{ end }}
  </ul>
</section>
{{ end }}
</body>
</html>`

func TestBuildPage_ServiceUptimeRendersAsLink(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "https://a.example",
	      "endpoint": "home_a", "gatus_host": "uptime-cloud" }
	  ]}]
	}`
	h, _ := newHandlerForTestWithTemplate(t, cfgJSON, richerTemplate, func(keys []string) map[string]gatus.Status {
		healthy := true
		return map[string]gatus.Status{
			"uptime-cloud|home_a": {
				Healthy:   &healthy,
				Uptime:    ptrF(99.95),
				DetailURL: "https://uptime-cloud.example.com/endpoints/home_a",
			},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	wantSubstrings := []string{
		// Anchor wraps the uptime pill.
		`<a href="https://uptime-cloud.example.com/endpoints/home_a"`,
		`target="_blank"`,
		`rel="noopener noreferrer"`,
		// Color-coded modifier class.
		`class="service-uptime service-uptime--good"`,
		// Visible text.
		`99.95%`,
	}
	for _, s := range wantSubstrings {
		if !strings.Contains(body, s) {
			t.Errorf("missing %q in body:\n%s", s, body)
		}
	}
}

// The section's uptime pill shows its lowest uptime, coloured by the
// thresholds a card uses, so it never reads better than a card below it
// (issue #24).
func TestPage_SectionUptimePillColouredByLowestUptime(t *testing.T) {
	healthy := true
	body := renderProductionPage(t, `{"servers":[{"name":"Home","services":[
	  {"name":"A","url":"u","endpoint":"home_a","gatus_host":"uptime-cloud"},
	  {"name":"B","url":"u","endpoint":"home_b","gatus_host":"uptime-cloud"}
	]}]}`, map[string]gatus.Status{
		"uptime-cloud|home_a": {Healthy: &healthy, Uptime: ptrF(100.0), DetailURL: "https://g/a"},
		"uptime-cloud|home_b": {Healthy: &healthy, Uptime: ptrF(92.0), DetailURL: "https://g/b"},
	})
	if !strings.Contains(body, `<span class="pill pill-healthy">`) {
		t.Errorf("expected the healthy counter; body:\n%s", body)
	}
	if !strings.Contains(body, `<span class="pill pill--warn">92.00% · 30d</span>`) {
		t.Errorf("expected the section pill at B's 92%% in the warning colour; body:\n%s", body)
	}
	if !strings.Contains(cardOf(t, body, "uptime-cloud|home_b"), `service-uptime--warn"`) {
		t.Errorf("expected the degraded (warn) pill on B at 92%%; body:\n%s", body)
	}
}

// Fonts come from oko itself, so the page asks no other host (issue #21).
func TestFonts_ServedFromTheBinary(t *testing.T) {
	h, _ := newHandlerForTest(t, `{"servers":[]}`, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/fonts/geist-sans-latin-cyrillic.var.woff2", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "font/woff2" || w.Body.Len() < 1000 {
		t.Fatalf("font: status %d, type %q, %d bytes", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	for _, path := range []string{"/fonts/OFL.txt", "/fonts/missing.woff2", "/fonts/..%2fembed.go"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, w.Code)
		}
	}
}

// Nothing the page loads (styles, fonts, scripts, icons) comes from
// another host; links a person clicks may (issue #21).
func TestPage_LoadsNothingFromAnotherHost(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"A","url":"https://a.example.com","product_url":"https://p.example.com"}
	]}]}`, nil)
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`<link[^>]*href="(https?:)?//`),
		regexp.MustCompile(`<(script|img|iframe)[^>]*src="(https?:)?//`),
		regexp.MustCompile(`url\(["']?(https?:)?//`),
		regexp.MustCompile(`@import`),
	} {
		if m := re.FindString(body); m != "" {
			t.Errorf("page loads from another host: %q", m)
		}
	}
	for _, want := range []string{`href="/fonts/geist-sans-latin-cyrillic.var.woff2"`, `url("/fonts/geist-mono-latin-cyrillic.var.woff2")`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing self-hosted font %s", want)
		}
	}
}

// The page follows the system's light or dark setting (issue #21).
func TestPage_FollowsSystemColourScheme(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[]}`, nil)
	for _, want := range []string{
		`<meta name="theme-color" content="#f3f4f6" media="(prefers-color-scheme: light)">`,
		`<meta name="theme-color" content="#08090c" media="(prefers-color-scheme: dark)">`,
		`@media (prefers-color-scheme: dark) {`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// A status board's top bar holds the brand mark, the title and the page's
// one control, the search; the content column follows it.
func TestPage_TopBarHoldsBrandAndSearch(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[]}`, nil)
	_, rest, ok := strings.Cut(body, `<header class="header">`)
	if !ok {
		t.Fatal("no top bar")
	}
	bar, after, ok := strings.Cut(rest, `</header>`)
	if !ok {
		t.Fatal("top bar never closes")
	}
	for _, want := range []string{`class="brand-mark"`, `<h1>`, `role="search"`, `id="search"`} {
		if !strings.Contains(bar, want) {
			t.Errorf("top bar is missing %s", want)
		}
	}
	if !strings.Contains(after, `<main>`) {
		t.Error("the content column does not follow the top bar")
	}
}

func TestBuildPage_DegradedSectionPillShowsDownServiceUptimeInDanger(t *testing.T) {
	// Section has one healthy service at 100% and one DOWN service at
	// 50%. The section pill shows the 50% in the danger colour, never a
	// green 100% beside the red counter (issue #24).
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "u", "endpoint": "home_a", "gatus_host": "uptime-cloud" },
	    { "name": "B", "url": "u", "endpoint": "home_b", "gatus_host": "uptime-cloud" }
	  ]}]
	}`
	h, _ := newHandlerForTestWithTemplate(t, cfgJSON, richerTemplate, func(keys []string) map[string]gatus.Status {
		healthy := true
		down := false
		return map[string]gatus.Status{
			"uptime-cloud|home_a": {Healthy: &healthy, Uptime: ptrF(100.0),
				DetailURL: "https://uptime-cloud.example.com/endpoints/home_a"},
			"uptime-cloud|home_b": {Healthy: &down, Uptime: ptrF(50.0),
				DetailURL: "https://uptime-cloud.example.com/endpoints/home_b"},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, `<span class="pill pill--bad">50.00% · 30d</span>`) {
		t.Errorf("expected the section pill at 50%% in the danger colour; body:\n%s", body)
	}
	if !strings.Contains(body, "1/2 healthy") {
		t.Errorf("expected 1/2 healthy counter; body:\n%s", body)
	}
	if !strings.Contains(body, "pill-degraded") {
		t.Errorf("expected degraded counter pill; body:\n%s", body)
	}
}

func TestBuildPage_NoUptimeOmitsColorClass(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "u", "endpoint": "home_a", "gatus_host": "uptime-cloud" }
	  ]}]
	}`
	// No gatus status → unknown → no uptime → no link, no class.
	h, _ := newHandlerForTestWithTemplate(t, cfgJSON, richerTemplate, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if strings.Contains(body, "service-uptime") {
		t.Errorf("expected no .service-uptime when unknown; body:\n%s", body)
	}
	if strings.Contains(body, "pill--") {
		t.Errorf("expected no pill--* class on section pill when no data; body:\n%s", body)
	}
}

// newHandlerForTestWithTemplate is a sibling of newHandlerForTest that
// takes an explicit template body. Lets each test pick the level of
// production fidelity it needs.
func newHandlerForTestWithTemplate(
	t *testing.T,
	configJSON, templateBody string,
	statusFn func(keys []string) map[string]gatus.Status,
) (http.Handler, *config.Config) {
	t.Helper()
	templatePath := writeTemplate(t, templateBody)
	cfg, _ := writeConfig(t, configJSON)
	c := cache.New(time.Hour, func(_ context.Context, keys []string) (map[string]gatus.Status, error) {
		if statusFn == nil {
			return map[string]gatus.Status{}, nil
		}
		return statusFn(keys), nil
	})
	t.Cleanup(c.Stop)
	h, err := NewHandler(c, cfg, templatePath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return h, cfg
}

// newHandlerWithProductionTemplate renders the real web/template.html so
// template changes are covered, not only the test mirrors above.
func newHandlerWithProductionTemplate(
	t *testing.T,
	configJSON string,
	statusFn func(keys []string) map[string]gatus.Status,
) (http.Handler, *config.Config) {
	t.Helper()
	cfg, _ := writeConfig(t, configJSON)
	c := cache.New(time.Hour, func(_ context.Context, keys []string) (map[string]gatus.Status, error) {
		if statusFn == nil {
			return map[string]gatus.Status{}, nil
		}
		return statusFn(keys), nil
	})
	t.Cleanup(c.Stop)
	h, err := NewHandler(c, cfg, filepath.Join("..", "..", "web", "template.html"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return h, cfg
}

// A section whose badges fail to load must not read "healthy" (issue #11).
func TestBuildPage_NoDataIsUnknownNotHealthy(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "u", "endpoint": "home_a", "gatus_host": "uptime-cloud" },
	    { "name": "B", "url": "u", "endpoint": "home_b", "gatus_host": "uptime-cloud" },
	    { "name": "C", "url": "u" }
	  ]}]
	}`
	h, _ := newHandlerWithProductionTemplate(t, cfgJSON, func(keys []string) map[string]gatus.Status {
		healthy := true
		// home_b is missing: its fetch failed.
		return map[string]gatus.Status{"uptime-cloud|home_a": {Healthy: &healthy}}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()

	// C has no gatus configured, so it is not "unknown"; it stays healthy.
	if !strings.Contains(body, "2/3 healthy · 1 unknown") {
		t.Errorf("expected '2/3 healthy · 1 unknown'; body:\n%s", body)
	}
	for _, want := range []string{
		`class="pill pill-unknown"`,
		`class="service service--unknown" data-endpoint="uptime-cloud|home_b"`,
		`service-uptime--unknown`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %q in body", want)
		}
	}
	for _, bad := range []string{"pill-healthy", "pill-degraded", "service--down"} {
		if strings.Contains(body, `class="pill `+bad) || strings.Contains(body, `class="service `+bad) {
			t.Errorf("unexpected %q in body", bad)
		}
	}
}

// A section where gatus gave no health answer for any service says
// "unknown" in the counter and on every card, in words and not only by
// the dashed border. One card still got an uptime number: that number
// alone must not paint the card green (issue #11).
func TestBuildPage_SectionWithNoHealthDataSaysUnknownOnEveryCard(t *testing.T) {
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "u", "endpoint": "home_a", "gatus_host": "uptime-cloud" },
	    { "name": "B", "url": "u", "endpoint": "home_b", "gatus_host": "uptime-cloud" }
	  ]}]
	}`
	h, _ := newHandlerWithProductionTemplate(t, cfgJSON, func(keys []string) map[string]gatus.Status {
		uptime := 100.0
		// home_a: both badges failed. home_b: only the uptime badge loaded.
		return map[string]gatus.Status{
			"uptime-cloud|home_b": {Uptime: &uptime, DetailURL: "https://uptime-cloud.example.com/endpoints/home_b"},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()

	if !strings.Contains(body, "0/2 healthy · 2 unknown") {
		t.Errorf("expected counter '0/2 healthy · 2 unknown'; body:\n%s", body)
	}
	if !strings.Contains(body, `class="pill pill-unknown"`) {
		t.Errorf("expected the section counter pill to be pill-unknown")
	}
	for _, bad := range []string{`class="pill pill-healthy"`, `class="pill pill-degraded"`, `class="pill pill--`} {
		if strings.Contains(body, bad) {
			t.Errorf("unexpected %q in a section with no health data", bad)
		}
	}

	cards := strings.Split(body, `<li class="service`)[1:]
	if len(cards) != 2 {
		t.Fatalf("expected 2 service cards, got %d", len(cards))
	}
	for i, card := range cards {
		card, _, _ = strings.Cut(card, "</li>")
		if !strings.HasPrefix(card, ` service--unknown"`) {
			t.Errorf("card %d: expected class service--unknown", i)
		}
		if !strings.Contains(card, ">unknown</span>") && !strings.Contains(card, ">unknown ↗</a>") {
			t.Errorf("card %d: expected the word \"unknown\" on the card; got:\n%s", i, card)
		}
		if strings.Contains(card, "service-uptime--good") {
			t.Errorf("card %d: an unknown service must not carry the green uptime pill; got:\n%s", i, card)
		}
	}
}

// A section with nothing but known-healthy services keeps the green pill
// and no "unknown" suffix; one with a down service stays red even when
// another service is unknown.
func TestBuildPage_CounterPillStates(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Good", "services": [
	      { "name": "A", "url": "u", "endpoint": "a", "gatus_host": "uptime-cloud" }
	    ]},
	    { "name": "Bad", "services": [
	      { "name": "B", "url": "u", "endpoint": "b", "gatus_host": "uptime-cloud" },
	      { "name": "C", "url": "u", "endpoint": "c", "gatus_host": "uptime-cloud" }
	    ]}
	  ]
	}`
	h, _ := newHandlerWithProductionTemplate(t, cfgJSON, func(keys []string) map[string]gatus.Status {
		up, down := true, false
		return map[string]gatus.Status{
			"uptime-cloud|a": {Healthy: &up},
			"uptime-cloud|b": {Healthy: &down},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	good, bad, _ := strings.Cut(body, `data-section="Bad"`)
	if !strings.Contains(good, `pill pill-healthy`) || !strings.Contains(good, "1/1 healthy") ||
		strings.Contains(good, "healthy · ") {
		t.Errorf("Good section should be plain healthy; got:\n%s", good)
	}
	if !strings.Contains(bad, `pill pill-degraded`) || !strings.Contains(bad, "0/2 healthy · 1 unknown") {
		t.Errorf("Bad section should be degraded with 1 unknown; got:\n%s", bad)
	}
}

// The footer's uptime link points at the configured gatus host, not a
// hardcoded "uptime-cloud.<DOMAIN>".
func TestBuildPage_FooterUptimeLinkFromConfig(t *testing.T) {
	h, cfg := newHandlerWithProductionTemplate(t, `{"servers":[{"name":"S","services":[{"name":"A","url":"u"}]}]}`, nil)
	cfg.UptimeHosts = []string{"status.example.org"}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), `href="https://status.example.org"`) {
		t.Errorf("expected footer link to the first UPTIME_HOSTS entry; body:\n%s", w.Body.String())
	}
}

// renderProductionPage renders the real template for one status map and
// returns the body.
func renderProductionPage(t *testing.T, cfgJSON string, status map[string]gatus.Status) string {
	t.Helper()
	h, _ := newHandlerWithProductionTemplate(t, cfgJSON, func([]string) map[string]gatus.Status { return status })
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d; body:\n%s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// cardOf returns the rendered <li> of the service with the given
// data-endpoint key.
func cardOf(t *testing.T, body, key string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, `data-endpoint="`+key+`"`)
	if !ok {
		t.Fatalf("no card for %q in body:\n%s", key, body)
	}
	card, _, _ := strings.Cut(rest, "</li>")
	return card
}

// The whole path, not a stubbed status map: gatus answers every badge
// request with an error, the real client, cache and template run, and
// the section must read "unknown", never "healthy" (issue #11).
func TestPage_SectionWhoseBadgesFailToLoadReadsUnknown(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gatus is down", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	fqdn := strings.TrimPrefix(srv.URL, "https://")
	short, _, _ := strings.Cut(fqdn, ".")

	client := gatus.NewClient([]string{fqdn}, 2*time.Second)
	client.SetHTTPClient(srv.Client())
	c := cache.New(time.Hour, client.FetchAll)
	t.Cleanup(c.Stop)
	cfg, _ := writeConfig(t, `{"servers":[{"name":"Home","services":[
	  {"name":"A","url":"u","endpoint":"home_a","gatus_host":"`+short+`"},
	  {"name":"B","url":"u","endpoint":"home_b","gatus_host":"`+short+`"}
	]}]}`)
	h, err := NewHandler(c, cfg, filepath.Join("..", "..", "web", "template.html"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()

	if !strings.Contains(body, `<span class="pill pill-unknown">`) || !strings.Contains(body, "0/2 healthy · 2 unknown") {
		t.Errorf("expected the unknown counter '0/2 healthy · 2 unknown'; body:\n%s", body)
	}
	if strings.Contains(body, `class="pill pill-healthy"`) || strings.Contains(body, `service-uptime--good"`) {
		t.Errorf("a section with no data must not read healthy; body:\n%s", body)
	}
	for _, key := range []string{short + "|home_a", short + "|home_b"} {
		card := cardOf(t, body, key)
		if !strings.Contains(card, `<span class="service-uptime service-uptime--unknown"`) || !strings.Contains(card, ">unknown</span>") {
			t.Errorf("card %s should say unknown; got:\n%s", key, card)
		}
	}
}

// A down service whose 30-day uptime is still high must not show the
// green uptime pill on its red card (issue #19): its pill says "down"
// in the danger colour, with the number beside it (issue #21).
func TestPage_DownCardShowsNoGreenUptimePill(t *testing.T) {
	down := false
	uptime := 99.8
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"D","url":"u","endpoint":"d","gatus_host":"uptime-cloud"}
	]}]}`, map[string]gatus.Status{
		"uptime-cloud|d": {Healthy: &down, Uptime: &uptime, DetailURL: "https://uptime-cloud.example.com/endpoints/d"},
	})
	card := cardOf(t, body, "uptime-cloud|d")
	if !strings.Contains(card, `class="service-uptime service-uptime--bad"`) || !strings.Contains(card, "down · 99.80% ↗") {
		t.Errorf("down card should say down in the danger pill; got:\n%s", card)
	}
	if strings.Contains(card, "service-uptime--good") {
		t.Errorf("down card carries the green uptime pill; got:\n%s", card)
	}
}

// An unknown card links to the service's gatus page whenever oko knows
// the address, and stays plain text when it does not (issue #19).
func TestPage_UnknownCardLinksToGatusWhenAddressKnown(t *testing.T) {
	uptime := 100.0
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"K","url":"u","endpoint":"k","gatus_host":"uptime-cloud"},
	  {"name":"N","url":"u","endpoint":"n","gatus_host":"uptime-cloud"}
	]}]}`, map[string]gatus.Status{
		// k: the health badge failed, the uptime badge loaded. n: both failed.
		"uptime-cloud|k": {Uptime: &uptime, DetailURL: "https://uptime-cloud.example.com/endpoints/k"},
	})
	known := cardOf(t, body, "uptime-cloud|k")
	if !strings.Contains(known, `<a href="https://uptime-cloud.example.com/endpoints/k"`) ||
		!strings.Contains(known, `class="service-uptime service-uptime--unknown"`) ||
		!strings.Contains(known, ">unknown ↗</a>") {
		t.Errorf("unknown card with a known address should link to gatus; got:\n%s", known)
	}
	unreached := cardOf(t, body, "uptime-cloud|n")
	if !strings.Contains(unreached, `<span class="service-uptime service-uptime--unknown"`) || strings.Contains(unreached, "endpoints/") {
		t.Errorf("unknown card without an address should be plain text; got:\n%s", unreached)
	}
}

// The section's uptime number never comes from a service whose card
// says "unknown" (issue #19).
func TestPage_SectionUptimeIgnoresUnknownServices(t *testing.T) {
	up := true
	unknownUptime, upUptime := 100.0, 91.0
	body := renderProductionPage(t, `{"servers":[
	  {"name":"Mixed","services":[
	    {"name":"U","url":"u","endpoint":"u","gatus_host":"uptime-cloud"},
	    {"name":"A","url":"u","endpoint":"a","gatus_host":"uptime-cloud"}
	  ]},
	  {"name":"OnlyUnknown","services":[
	    {"name":"V","url":"u","endpoint":"v","gatus_host":"uptime-cloud"}
	  ]}
	]}`, map[string]gatus.Status{
		"uptime-cloud|u": {Uptime: &unknownUptime},
		"uptime-cloud|a": {Healthy: &up, Uptime: &upUptime},
		"uptime-cloud|v": {Uptime: &unknownUptime},
	})
	mixed, only, _ := strings.Cut(body, `data-section="OnlyUnknown"`)
	if !strings.Contains(mixed, "91.00% · 30d") || strings.Contains(mixed, "100.00% · 30d") {
		t.Errorf("Mixed section should show 91.00%%, not the unknown service's 100%%; got:\n%s", mixed)
	}
	if !strings.Contains(only, `<span class="pill">—</span>`) || strings.Contains(only, "100.00% · 30d") {
		t.Errorf("a section of unknown services should show no uptime number; got:\n%s", only)
	}
}

// A service without product_url renders no product link: an empty one
// has no accessible name and opens the dashboard itself (issue #19).
func TestPage_ServiceWithoutProductURLRendersNoProductLink(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"Bare","url":"https://bare.example.com"},
	  {"name":"Linked","url":"https://linked.example.com","product":"Gitea","product_url":"https://gitea.io"}
	]}]}`, nil)
	if strings.Contains(body, `href=""`) {
		t.Errorf("found an empty link; body:\n%s", body)
	}
	if got := strings.Count(body, `class="service-product"`); got != 1 {
		t.Errorf("expected 1 product link (Linked only), got %d", got)
	}
	if !strings.Contains(body, `href="https://gitea.io"`) {
		t.Errorf("expected the product link for Linked")
	}
}

// renderWithBranding renders the real template with the branding fields
// of cfg set by edit, and returns the body.
func renderWithBranding(t *testing.T, edit func(*config.Config)) string {
	t.Helper()
	h, cfg := newHandlerWithProductionTemplate(t, `{"servers":[{"name":"S","services":[{"name":"A","url":"u"}]}]}`, nil)
	edit(cfg)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d; body:\n%s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestPage_NoBrandingWhenUnset(t *testing.T) {
	body := renderWithBranding(t, func(*config.Config) {})
	if strings.Contains(body, "<iframe") {
		t.Errorf("header strip rendered without HEADER_STRIP_URL; body:\n%s", body)
	}
	if strings.Contains(body, "Powered by") {
		t.Errorf("powered-by rendered without POWERED_BY; body:\n%s", body)
	}
}

func TestPage_PoweredByLinksToRepoWhenOn(t *testing.T) {
	body := renderWithBranding(t, func(c *config.Config) { c.PoweredBy = true })
	_, footer, _ := strings.Cut(body, `<footer class="footer">`)
	if !strings.Contains(footer, `Powered by <a href="https://github.com/spy4x/oko"`) {
		t.Errorf("footer has no powered-by link; footer:\n%s", footer)
	}
}

func TestPage_HeaderStripIsSandboxedIframeAboveHeader(t *testing.T) {
	body := renderWithBranding(t, func(c *config.Config) {
		c.HeaderStripURL = "https://example.com/strip"
		c.HeaderStripHeight = 56
	})
	frame, _, ok := strings.Cut(body, `<header class="header">`)
	if !ok {
		t.Fatalf("no header; body:\n%s", body)
	}
	for _, want := range []string{
		`<iframe class="header-strip" src="https://example.com/strip" height="56"`,
		`title="Site navigation"`,
		`sandbox="allow-scripts allow-popups allow-top-navigation-by-user-activation allow-popups-to-escape-sandbox"`,
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("missing %s above the header; body:\n%s", want, body)
		}
	}
	if strings.Contains(frame, "allow-same-origin") {
		t.Errorf("strip may reach the dashboard: allow-same-origin set")
	}
}

func TestPage_HeaderStripURLIsEscaped(t *testing.T) {
	body := renderWithBranding(t, func(c *config.Config) {
		c.HeaderStripURL = `https://example.com/?q="><script>alert(1)</script>`
		c.HeaderStripHeight = 48
	})
	if strings.Contains(body, `"><script>alert(1)`) {
		t.Errorf("strip URL broke out of the src attribute; body:\n%s", body)
	}
	if !strings.Contains(body, `src="https://example.com/?q=%22%3e%3cscript%3ealert%281%29%3c/script%3e"`) {
		t.Errorf("strip URL not percent-encoded in src; body:\n%s", body)
	}
}

// Config.Load rejects a javascript: URL; the template must refuse it too,
// in case a later change skips the check.
func TestPage_HeaderStripJavascriptURLIsNeutralised(t *testing.T) {
	body := renderWithBranding(t, func(c *config.Config) {
		c.HeaderStripURL = "javascript:alert(1)"
		c.HeaderStripHeight = 48
	})
	if strings.Contains(body, `src="javascript:`) {
		t.Errorf("javascript: URL reached the iframe src; body:\n%s", body)
	}
}

// Every field the search matches on is on the card, so the page works
// from the HTML alone (issue #25).
func TestPage_CardCarriesTheSearchFields(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"Cloud","services":[
	  {"name":"Grafana","url":"https://grafana.${DOMAIN}/d","aliases":["graf","дашборды"],
	   "product":"Grafana Labs","description":"Dashboards","endpoint":"g","gatus_host":"uptime-cloud"}
	]}]}`, nil)
	card := cardOf(t, body, "uptime-cloud|g")
	for _, want := range []string{
		`data-name="Grafana"`,
		`data-aliases="graf|дашборды"`,
		`data-product="Grafana Labs"`,
		`data-host="grafana"`,
		`data-description="Dashboards"`,
		`data-server="Cloud"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %s; got:\n%s", want, card)
		}
	}
}

func TestPage_AliasWithHTMLIsEscaped(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"X","url":"u","aliases":["\"><script>alert(1)</script>"],"endpoint":"x","gatus_host":"uptime-cloud"}
	]}]}`, nil)
	card := cardOf(t, body, "uptime-cloud|x")
	if strings.Contains(card, "<script>alert(1)") {
		t.Fatalf("alias reached the page as HTML; card:\n%s", card)
	}
	if !strings.Contains(card, `data-aliases="&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`) {
		t.Errorf("alias not rendered as escaped text; card:\n%s", card)
	}
}

func TestPage_HiddenServiceIsNotSearchable(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"Shown","url":"u"},
	  {"name":"Secret","url":"v","aliases":["hush"],"hidden":true}
	]}]}`, nil)
	if strings.Contains(body, "Secret") || strings.Contains(body, "hush") {
		t.Errorf("hidden service reached the page; body:\n%s", body)
	}
}

// A down card's main link opens the service, so the launcher opens it
// like any other; the uptime pill still leads to the uptime page.
func TestPage_DownCardMainLinkOpensTheService(t *testing.T) {
	down := false
	uptime := 97.0
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"D","url":"https://d.example.com","endpoint":"d","gatus_host":"uptime-cloud"}
	]}]}`, map[string]gatus.Status{
		"uptime-cloud|d": {Healthy: &down, Uptime: &uptime, DetailURL: "https://uptime-cloud.example.com/endpoints/d"},
	})
	card := cardOf(t, body, "uptime-cloud|d")
	if !strings.Contains(card, `<a href="https://d.example.com" target="_blank" rel="noopener" class="service-main"`) {
		t.Errorf("down card's main link should open the service; card:\n%s", card)
	}
	if got := strings.Count(card, `href="https://uptime-cloud.example.com/endpoints/d"`); got != 1 {
		t.Errorf("want one link to the uptime page (the pill), got %d; card:\n%s", got, card)
	}
}

// The matcher is inlined, so the launcher needs no second request.
func TestPage_InlinesTheMatcher(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[{"name":"A","url":"u"}]}]}`, nil)
	if !strings.Contains(body, "globalThis.okoSearch = (() =>") {
		t.Errorf("page lacks the inlined matcher")
	}
	if strings.Contains(body, `<script src=`) {
		t.Errorf("page loads a script from elsewhere")
	}
}

func TestHostLabel(t *testing.T) {
	for in, want := range map[string]string{
		"https://grafana.example.com/x": "grafana",
		"https://localhost:3000":        "localhost",
		"relative/path":                 "",
		"%zz":                           "",
	} {
		if got := hostLabel(in); got != want {
			t.Errorf("hostLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// The page lets html/template filter link schemes: a javascript: URL in
// the catalog renders as an inert link, never a live one (issue #23).
func TestPage_JavascriptURLInCatalogIsNeutralised(t *testing.T) {
	body := renderProductionPage(t, `{"servers":[{"name":"S","services":[
	  {"name":"Evil","url":"javascript:alert(1)","product":"P","product_url":"JavaScript:alert(2)"}
	]}]}`, nil)
	if strings.Contains(strings.ToLower(body), `href="javascript:`) {
		t.Errorf("javascript: URL reached an href; body:\n%s", body)
	}
	if strings.Count(body, `href="#ZgotmplZ"`) != 2 {
		t.Errorf("expected both links replaced by html/template's inert #ZgotmplZ")
	}
}

func TestBuildPage_DegradedSectionPillIsBadEvenAtHighUptime(t *testing.T) {
	// A service that is down now but kept 98% over 30 days: the section
	// pill must not read green or yellow beside the red "1/2 healthy"
	// counter, so a degraded section's pill is always the danger colour.
	cfgJSON := `{
	  "servers": [{ "name": "Home", "services": [
	    { "name": "A", "url": "u", "endpoint": "home_a", "gatus_host": "uptime-cloud" },
	    { "name": "B", "url": "u", "endpoint": "home_b", "gatus_host": "uptime-cloud" }
	  ]}]
	}`
	h, _ := newHandlerForTestWithTemplate(t, cfgJSON, richerTemplate, func(keys []string) map[string]gatus.Status {
		healthy := true
		down := false
		return map[string]gatus.Status{
			"uptime-cloud|home_a": {Healthy: &healthy, Uptime: ptrF(100.0)},
			"uptime-cloud|home_b": {Healthy: &down, Uptime: ptrF(98.0)},
		}
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	body := w.Body.String()
	if !strings.Contains(body, `<span class="pill pill--bad">98.00% · 30d</span>`) {
		t.Errorf("expected the degraded section pill in the danger colour; body:\n%s", body)
	}
}

// #51: a failed ?refresh=1 served the stale page but fetched Gatus a second
// time through Get, and told the browser it could cache that page.
func TestHandler_RefreshFailureServesStaleWithoutSecondFetch(t *testing.T) {
	cfgJSON := `{
	  "servers": [
	    { "name": "Home", "services": [
	      { "name": "Auth", "url": "https://auth.${DOMAIN}",
	        "endpoint": "home_authelia", "gatus_host": "uptime-cloud" }
	    ]}
	  ]
	}`
	templatePath := writeTemplate(t, minimalTemplate)
	cfg, _ := writeConfig(t, cfgJSON)

	var hits int
	healthy := true
	c := cache.New(time.Millisecond, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		hits++
		if hits > 1 {
			return nil, errors.New("gatus is down")
		}
		return map[string]gatus.Status{"uptime-cloud|home_authelia": {Healthy: &healthy}}, nil
	})
	t.Cleanup(c.Stop)

	h, err := NewHandler(c, cfg, templatePath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 {
		t.Fatalf("first request status=%d", w.Code)
	}
	// Stop the ticker first, so only the requests below fetch, then let the
	// snapshot expire.
	c.Stop()
	time.Sleep(5 * time.Millisecond)
	before := hits

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/?refresh=1", nil))
	if w.Code != 200 {
		t.Fatalf("refresh status=%d", w.Code)
	}
	if got := hits - before; got != 1 {
		t.Fatalf("fetcher called %d times for one failed refresh, want 1 (no second fetch)", got)
	}
	if !strings.Contains(w.Body.String(), `data-endpoint="uptime-cloud|home_authelia"`) {
		t.Error("stale snapshot was not served on a failed refresh")
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}
