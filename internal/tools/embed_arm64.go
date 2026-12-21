//go:build arm64

package tools

import "embed"

// binFS holds the tools for this architecture, gzipped, if make built
// them (bin/arm64/README.md).
//
//go:embed bin/arm64
var binFS embed.FS

const binDir = "bin/arm64"
