// Package web holds the page's assets that ship inside the binary.
//
// template.html stays a file on disk (TEMPLATE_PATH can replace it); the
// search matcher is embedded so the page needs no second request and the
// matcher always matches the binary's version.
package web

import "embed"

// SearchJS is the launcher's matcher (search.js), inlined into the page.
//
//go:embed search.js
var SearchJS string

// Fonts holds Geist Sans and Geist Mono, served by oko itself at /fonts/ so
// the page asks no font CDN and still renders in its own type offline.
//
// Source: the npm package geist@1.7.2 (dist/fonts/Geist-Variable.woff2 and
// GeistMono-Variable.woff2), cut to Latin and Cyrillic with fontTools 4.60.1;
// the same files spy4x/pursekin serves (libs/ui/brand.css has the recipe).
// Licence: SIL Open Font License 1.1, in fonts/OFL.txt.
//
//go:embed fonts/*.woff2 fonts/OFL.txt
var Fonts embed.FS
