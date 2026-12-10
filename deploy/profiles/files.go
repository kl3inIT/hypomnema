// Package profiles holds the worker profiles a new deployment starts with (architect, explorer, implementer,
// reviewer). They are built into the control plane's binary, which applies each one that is missing at start, so
// that the files stay the one home of the prompts and their provenance (issue #2438; Gitea embeds its defaults,
// modules/options/options_bindata.go:18).
package profiles

import "embed"

// Files are this folder's profile files, at their names.
//
//go:embed architect.yaml explorer.yaml implementer.yaml reviewer.yaml
var Files embed.FS
