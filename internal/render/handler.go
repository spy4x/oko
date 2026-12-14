// Package render wires the HTTP handler to the html/template.
//
// The handler is responsible for:
//  1. Reading the current catalog (file-config, mtime-cached).
//  2. Fetching the current gatus status snapshot (cache-backed).
//  3. Building a PageData value (sections, per-section counter + uptime
//     pills, per-service health/uptime).
//  4. Executing the template.
//
// All templated user input is escaped by html/template. The template
// file itself is trusted (ships in the image); only the catalog data is
// user-supplied, and it's loaded from a file the operator controls — not
// from request input.
package render

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/spy4x/oko/internal/cache"
	"github.com/spy4x/oko/internal/config"
	"github.com/spy4x/oko/internal/gatus"
	"github.com/spy4x/oko/web"
)

// Defaults applied to PageData when the catalog has no explicit values.
const (
	DefaultTitle    = "Service dashboard"
	DefaultSubtitle = "Single page for every self-hosted service — search, jump, check status"
)

// PageData is what the template receives.
type PageData struct {
	Title       string
	Subtitle    string
	Domain      string
	UptimeURL   string // first gatus instance, for the footer link; "" hides it
	GeneratedAt string
	Sections    []SectionView

	PoweredBy         bool   // footer credit to the oko repo
	HeaderStripURL    string // iframe src above the header; "" hides it
	HeaderStripHeight int    // iframe height in px
}

// SectionView is one rendered group on the page (Home, Cloud, ...).
type SectionView struct {
	Name        string
	Counter     string // "23/24 healthy", or "18/22 healthy · 4 unknown"
	Uptime      string // lowest 30-day uptime, "83.33% · 30d", or "—"
	UptimeClass string // the pill's colour, uptimeClass() of that lowest; "" with no number
	AllGood     bool   // every service healthy, none unknown
	Degraded    bool   // at least one service is down
	Services    []ServiceView
}

// ServiceView is one card. Healthy is the user-facing state: unknown is
// treated as true (no red border). Down is the strict state: only true
// when gatus explicitly reports false. Unknown is set when the service
// has gatus configured but gatus gave no health answer; it is shown as
// "unknown" and never counted as healthy in the section counter.
type ServiceView struct {
	Name        string
	Aliases     string // the catalog's aliases joined with "|", for the search field
	Host        string // first label of the URL's host, for the search field
	Server      string // the section's name, for the search field
	Product     string
	ProductURL  string
	URL         string
	Icon        string
	Description string
	Healthy     bool
	Down        bool
	Unknown     bool
	Uptime      string // formatted "99.95%" or ""
	UptimeClass string // CSS modifier for the pill: "good"/"warn"/"bad", ""; a down card's pill is always danger (template)
	DetailURL   string // gatus per-endpoint detail page (set when either badge loaded)
	Endpoint    string
}

// NewHandler returns an http.Handler that renders the dashboard.
//
// cfg.TemplatePath is the template file (separate from cfg.ConfigPath,
// which is the catalog). Both default to /app/web/template.html and
// /app/config.json respectively.
//
// The template is parsed lazily on first request so a missing/broken
// template fails the first GET instead of process startup — easier to
// diagnose via the live URL.
func NewHandler(c *cache.Cache, cfg *config.Config, templatePath string, logger *slog.Logger) (http.Handler, error) {
	if templatePath == "" {
		return nil, fmt.Errorf("template path is empty")
	}
	parsed, err := template.New(filepath.Base(templatePath)).Funcs(funcMap()).ParseFiles(templatePath)
	if err != nil {
		return nil, fmt.Errorf("parse template %q: %w", templatePath, err)
	}
	tmplName := parsed.Name()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		file, err := cfg.File()
		if err != nil {
			logger.Error("config load failed", slog.Any("err", err))
			http.Error(w, "config load error: "+err.Error(), http.StatusInternalServerError)
			return
		}

		force := r.URL.Query().Get("refresh") == "1"
		status, err := fetchStatuses(r.Context(), c, file.EndpointKeys(), force)
		if err != nil {
			logger.Warn("gatus fetch failed; rendering with empty status", slog.Any("err", err))
			if status == nil {
				status = map[string]gatus.Status{}
			}
		}

		data := buildPage(cfg.Domain, file, status)
		if len(cfg.UptimeHosts) > 0 {
			data.UptimeURL = "https://" + cfg.UptimeHosts[0]
		}
		data.PoweredBy = cfg.PoweredBy
		data.HeaderStripURL = cfg.HeaderStripURL
		data.HeaderStripHeight = cfg.HeaderStripHeight

		var buf bytes.Buffer
		if err := parsed.ExecuteTemplate(&buf, tmplName, data); err != nil {
			logger.Error("template execute failed", slog.Any("err", err))
			http.Error(w, "render error: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if force {
			// ?refresh=1 asks for a fresh answer: a shared cache must not
			// keep the stale page it just replaced (#51).
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=30")
		}
		_, _ = w.Write(buf.Bytes())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	// The page's fonts, from the binary. Cached for a year: a new font
	// version ships under a new file name.
	mux.HandleFunc("GET /fonts/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		body, err := fs.ReadFile(web.Fonts, "fonts/"+name)
		if err != nil || !strings.HasSuffix(name, ".woff2") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "font/woff2")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(body)
	})
	return mux, nil
}

// fetchStatuses routes to Refresh or Get based on the bypass flag.
func fetchStatuses(ctx context.Context, c *cache.Cache, keys []string, force bool) (map[string]gatus.Status, error) {
	if force {
		if err := c.Refresh(ctx, keys); err != nil {
			// Better stale than nothing, and a stale read, not a second
			// fan-out: Get would fetch again while this refresh is failing.
			if stale, ok := c.Stale(keys); ok {
				return stale, err
			}
			return nil, err
		}
	}
	return c.Get(ctx, keys)
}

// buildPage assembles PageData from the catalog and the status map.
//
// Sections are rendered in the order they appear in the catalog (which
// matches the JSON array order — operators control it directly).
//
// Per-section Counter shows "healthy/total", plus the unknown count when
// there is one: a service gatus gave no answer for is not healthy.
// Per-section Uptime shows the lowest 30-day uptime across that section's
// services with known health and a known number: the worst number on the
// cards below. Its pill is coloured by the same thresholds as a card's
// (uptimeClass), so the header never reads better than a card in it, and
// it is "bad" whenever a service in the section is down.
func buildPage(domain string, file config.FileConfig, status map[string]gatus.Status) PageData {
	title := file.Title
	if title == "" {
		title = DefaultTitle
	}
	subtitle := file.Subtitle
	if subtitle == "" {
		subtitle = DefaultSubtitle
	}

	sections := make([]SectionView, 0, len(file.Servers))
	now := time.Now().UTC().Format(time.RFC3339)

	for _, server := range file.Servers {
		var sec SectionView
		healthy, unknown := 0, 0
		var minUptime *float64

		for _, svc := range server.Services {
			if svc.Hidden {
				continue
			}
			var st gatus.Status
			if k := svc.Key(); k != "" {
				st = status[k]
			}
			sv := serviceViewFrom(svc, domain, st)
			sv.Server = server.Name
			sec.Services = append(sec.Services, sv)

			switch {
			case sv.Unknown:
				unknown++
			case sv.Down:
				sec.Degraded = true
			default:
				healthy++
			}
			// An unknown service's number stays out of the section's
			// uptime: its own card hides it, so the header must not
			// show it either.
			if st.Uptime != nil && !sv.Unknown && (minUptime == nil || *st.Uptime < *minUptime) {
				minUptime = st.Uptime
			}
		}

		if len(sec.Services) == 0 {
			continue
		}

		total := len(sec.Services)
		sec.Name = server.Name
		sec.Counter = fmt.Sprintf("%d/%d healthy", healthy, total)
		if unknown > 0 {
			sec.Counter += fmt.Sprintf(" · %d unknown", unknown)
		}
		sec.AllGood = healthy == total
		if minUptime != nil {
			sec.Uptime = fmt.Sprintf("%.2f%% · 30d", *minUptime)
			sec.UptimeClass = uptimeClass(minUptime)
			// A service that is down now makes the section bad, whatever
			// its 30-day number, so the pill agrees with the red counter.
			if sec.Degraded {
				sec.UptimeClass = "bad"
			}
		} else {
			sec.Uptime = "—"
		}
		sections = append(sections, sec)
	}

	return PageData{
		Title:       title,
		Subtitle:    subtitle,
		Domain:      domain,
		GeneratedAt: now,
		Sections:    sections,
	}
}

func serviceViewFrom(s config.Service, domain string, st gatus.Status) ServiceView {
	link := s.URL
	if strings.Contains(link, "${DOMAIN}") {
		link = strings.ReplaceAll(link, "${DOMAIN}", domain)
	}
	sv := ServiceView{
		Name:        s.Name,
		Aliases:     strings.Join(s.Aliases, "|"),
		Host:        hostLabel(link),
		Product:     s.Product,
		ProductURL:  s.ProductURL,
		URL:         link,
		Icon:        s.Icon,
		Description: s.Description,
		Healthy:     true, // unknown treated as healthy (no red border)
		Down:        false,
		Uptime:      "",
		DetailURL:   st.DetailURL,
		Endpoint:    s.Key(),
	}
	if st.Healthy != nil {
		sv.Down = !*st.Healthy
		sv.Healthy = *st.Healthy
	} else if s.HasGatus() {
		sv.Unknown = true
	}
	if st.Uptime != nil {
		sv.Uptime = fmt.Sprintf("%.2f%%", *st.Uptime)
		sv.UptimeClass = uptimeClass(st.Uptime)
	}
	return sv
}

// hostLabel is the first label of the link's host ("grafana" for
// https://grafana.example.com/x), which people often remember a service
// by. "" when the link has no host.
func hostLabel(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	label, _, _ := strings.Cut(u.Hostname(), ".")
	return label
}

// uptimeClass maps a 0..100 uptime percentage to a CSS modifier.
//
// Three tiers, the page's one health scale (up, degraded, down), drawn in
// the house success, warning and danger colours:
//
//	≥95%   good  success
//	80-95% warn  warning
//	<80%   bad   danger
//
// The class names are the suffixes of the template's
// `service-uptime--X`, so they stay in sync with the CSS.
//
// nil → "" — caller decides how to render the absence (we just don't
// emit a class).
func uptimeClass(pct *float64) string {
	if pct == nil {
		return ""
	}
	switch {
	case *pct >= 95.0:
		return "good"
	case *pct >= 80.0:
		return "warn"
	default:
		return "bad"
	}
}

// funcMap exposes helpers to the template.
func funcMap() template.FuncMap {
	return template.FuncMap{
		// searchJS is the launcher's matcher, embedded from web/search.js:
		// a file of this repository, never catalog data.
		"searchJS": func() template.JS { return template.JS(web.SearchJS) },
	}
}
