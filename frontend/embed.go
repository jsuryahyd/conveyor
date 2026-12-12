// Package frontend embeds the built UI, for the desktop app and for `conveyor serve`.
package frontend

import "embed"

// Dist holds dist/; only .gitkeep until `npm run build` (or `wails build`) has run.
//
//go:embed all:dist
var Dist embed.FS
