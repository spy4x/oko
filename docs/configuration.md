# Configuration

oko reads two things: a JSON catalog of your services, and a few environment
variables. The quick start in the [README](../README.md#quick-start) shows the
minimum.

## `config.json` — the catalog

```json
{
  "title": "Service dashboard",
  "subtitle": "Single page for every self-hosted service — search, jump, check status",
  "servers": [
    {
      "name": "Home",
      "services": [
        {
          "name":         "Audiobooks",
          "url":          "https://books.${DOMAIN}",
          "icon":         "📚",
          "description":  "Audiobook and podcast library with streaming",
          "aliases":      ["podcasts", "книги"],
          "product":      "Audiobookshelf",
          "product_url":  "https://www.audiobookshelf.org/",
          "endpoint":     "home_audiobookshelf",
          "gatus_host":   "uptime-cloud"
        }
      ]
    }
  ]
}
```

**Required**: `servers[].name`, `servers[].services[].name`,
`servers[].services[].url`.

**Optional**: everything else. The `icon` field accepts any emoji or
short text. The `product` + `product_url` pair is shown as a small
attribution link below the description, only when `product_url` is
set. The `endpoint` + `gatus_host` pair is the gatus lookup: set both
or neither, because a catalog with
only one of them is rejected. With neither, the service always
renders as healthy (no status pill). `hidden: true` skips rendering
the card but still runs the gatus fetch — useful when phasing out
a service.

**`aliases`**: other names the search finds a service by, such as
`["graf", "metrics", "дашборды"]`. The search already ignores case and
accents, reads `ё` as `е` and Cyrillic as Latin, so `gosuslugi` finds
"ГосУслуги" with no alias; aliases are for real synonyms. An alias may
not contain `|`. A card found through an alias says so: `alias "graf"`.

**Search**: each query word must start a word of the service's name,
aliases, product, the first label of its URL host, description or server
name. When nothing matches, the query is read in the other keyboard
layout (ЙЦУКЕН and QWERTY), then with one typo allowed in words of four
letters or more; the page says "Showing results for …" when that
happened. Best first: exact name or alias, name prefix, a word of the
name or an alias, product, host, description, server, typo; ties keep
config order, so the same query always opens the same service. The
keys are in the [README](../README.md#why-oko). Hidden services are not
searchable.

**`${DOMAIN}` substitution**: in `url`, the literal token `${DOMAIN}`
is replaced at render time with the `DOMAIN` env var. No other env
vars are interpolated.

**Link schemes**: `url` and `product_url` may be `http`, `https`,
`mailto` or a relative path. Any other scheme (`javascript:`, `ftp:`,
`ssh:`, an app link such as `obsidian://`) renders as a link that does
nothing.

**Render order** matches JSON array order, both for servers and for
services within a server. Empty server groups are skipped.

## Environment

| Var                 | Default      | Description                                          |
| ------------------- | ------------ | ---------------------------------------------------- |
| `DOMAIN`            | *(required)* | Base domain (substituted into `${DOMAIN}`)           |
| `UPTIME_HOSTS`      | *(required)* | Comma-separated gatus FQDNs                          |
| `PORT`              | `8080`       | Listen port                                          |
| `UPTIME_TIMEOUT_SECS` | `5`        | Per-fetch timeout                                    |
| `CACHE_TTL_SECS`    | `60`         | In-memory cache TTL                                  |
| `TEMPLATE_PATH`     | `/app/web/template.html` | Override template path                       |
| `CONFIG_PATH`       | `/app/config.json`       | Override catalog path                        |
| `POWERED_BY`        | off          | `true` or `1` adds "Powered by oko" to the footer    |
| `HEADER_STRIP_URL`  | off          | http(s) page shown in a sandboxed iframe above the header; it cannot read the dashboard |
| `HEADER_STRIP_HEIGHT` | `48`       | Height of that iframe in px, a whole number above 0  |

## Health parsing

For each service with `endpoint` + `gatus_host` set, Oko fans out two
GETs in parallel:

- `https://<gatus>/api/v1/endpoints/<endpoint>/health/badge.svg` —
  value text `up` or `down`; if the text is missing, the fill colour
  (`#40cc11` up, `#c7130a` or `#e05d44` down). `?` or anything else →
  unknown.
- `https://<gatus>/api/v1/endpoints/<endpoint>/uptimes/30d/badge.svg`
  — 30-day uptime percentage parsed from the `<text>` element via the
  regex `>\s*([\d.]+)%\s*<`. No match → unknown → omit the uptime
  pill.

A failed fetch leaves the service as **unknown**: no red border, a
dashed "unknown" marker, and not counted as healthy. Unknown is not
down; it usually means gatus itself or the network is broken. The
background refresh retries unknown services every `CACHE_TTL_SECS`.

These rules mirror gatus's default badge SVGs. If gatus changes its
colours or text format, `internal/gatus/client.go` needs updating.
