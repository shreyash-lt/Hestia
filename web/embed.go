// Package web holds the hub's single-page UI, embedded into the binary so the
// hub is one file with no build step (DESIGN.md §10).
package web

import "embed"

//go:embed index.html app.js styles.css
var FS embed.FS
