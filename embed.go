// Package fic embeds the files shipped inside the binary.
package fic

import "embed"

// Skills holds skills/fattureincloud: SKILL.md and references/*.md, printed
// by `fic skill` and installed by `fic skill install`.
//
//go:embed skills/fattureincloud
var Skills embed.FS
