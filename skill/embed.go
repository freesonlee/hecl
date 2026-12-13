// Package skill carries the agent skill inside the hecl binary.
package skill

import "embed"

//go:embed hecl
var Files embed.FS
