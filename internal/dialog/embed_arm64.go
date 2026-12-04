//go:build arm64

package dialog

import "embed"

// helperFS holds gtkdialog for this architecture, gzipped, if make built
// it (bin/arm64/README.md).
//
//go:embed bin/arm64
var helperFS embed.FS

const helperFile = "bin/arm64/cellar-dialog.gz"
