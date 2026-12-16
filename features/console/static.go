package main

import "embed"

// staticFiles embeds the frontend assets (design system + vendored uPlot) so
// the console binary is self-contained: no external static path, no Node
// build step, `go build` produces everything.
//
//go:embed static
var staticFiles embed.FS
