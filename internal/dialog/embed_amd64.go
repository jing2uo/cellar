//go:build amd64

package dialog

import "embed"

// helperFS holds gtkdialog for this architecture, gzipped, if make built
// it (bin/amd64/README.md).
//
//go:embed bin/amd64
var helperFS embed.FS

const helperFile = "bin/amd64/cellar-dialog.gz"
