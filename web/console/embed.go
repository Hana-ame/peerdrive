// Package console embeds the management console static assets so the p2pdrive
// binary can serve "/" without a web/console directory on disk.
package console

import "embed"

// FS contains the management console files served at "/".
//
//go:embed index.html console.css console.js
var FS embed.FS
