// Package payload is what offload copies to <workspace>/.offload/ on the machine: the bootstrap
// that prepares and runs each command, and shims put first on its PATH.
package payload

import "embed"

//go:embed bootstrap.sh bin
var FS embed.FS
