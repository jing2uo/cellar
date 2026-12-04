//go:build !amd64 && !arm64

package dialog

import "embed"

// helperFS is empty: gtkdialog is built for amd64 and arm64 only.
var helperFS embed.FS

const helperFile = ""
