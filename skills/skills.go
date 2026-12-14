// Package skills holds the skill texts the installer writes for AI agents.
package skills

import _ "embed"

// TaraBroker is the tara-broker skill: how an agent connects to the broker
// and reads through it.
//
//go:embed tara-broker/SKILL.md
var TaraBroker string
