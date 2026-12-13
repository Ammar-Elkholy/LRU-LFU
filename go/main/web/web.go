// Package web holds the single-page GUI served by the weblab bridge.
package web

import _ "embed"

// Index is web/index.html, compiled into the binary.
//
//go:embed index.html
var Index []byte
