// Package skills holds the Sagitta agent skill, embedded in the binary so
// `sagitta skill install` can publish it.
package skills

import _ "embed"

// Sagitta is the skill's SKILL.md.
//
//go:embed sagitta/SKILL.md
var Sagitta string
