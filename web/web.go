// Package web embeds the single-page admin console UI.
package web

import _ "embed"

// IndexHTML is the admin console single-page application.
//
//go:embed index.html
var IndexHTML []byte
