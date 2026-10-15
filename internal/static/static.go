// Package static holds the app's own web files: its icons and the importer's settings section.
package static

import "embed"

//go:embed favicon.svg apple-touch-icon.png import.js
var FS embed.FS
