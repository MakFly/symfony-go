// Package templates embeds the templates in the binary, so that a
// production build is a single self-contained file. In debug mode the
// framework reads them from disk instead: edit and refresh.
package templates

import "embed"

// FS holds every file of this directory.
//
//go:embed all:*
var FS embed.FS
