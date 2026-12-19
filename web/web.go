// Package web holds the HTML templates and static files of the website.
// They are embedded into the server binary, so deploying means copying one file.
package web

import "embed"

//go:embed templates static
var Files embed.FS
