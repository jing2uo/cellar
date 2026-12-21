//go:build amd64

package tools

import "embed"

// binFS holds the tools for this architecture, gzipped, if make built
// them (bin/amd64/README.md).
//
//go:embed bin/amd64
var binFS embed.FS

const binDir = "bin/amd64"
