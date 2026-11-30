// Package web holds the page's assets that ship inside the binary.
//
// template.html stays a file on disk (TEMPLATE_PATH can replace it); the
// search matcher is embedded so the page needs no second request and the
// matcher always matches the binary's version.
package web

import _ "embed"

// SearchJS is the launcher's matcher (search.js), inlined into the page.
//
//go:embed search.js
var SearchJS string
