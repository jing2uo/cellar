//go:build !amd64 && !arm64

package tools

import "embed"

// binFS is empty: the tools are built for amd64 and arm64 only.
var binFS embed.FS

const binDir = ""
