// Package skill embeds SKILL.md, printed by `offload skill`.
package skill

import _ "embed"

//go:embed SKILL.md
var Markdown string
