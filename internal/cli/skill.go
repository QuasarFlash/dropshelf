package cli

import _ "embed"

// skillMD is the CLI's own skill, dropshelf-cli: how an agent works on drops with this CLI. It ships
// in the binary, so it always describes the commands of the CLI that installs it (CLI skills design).
//
//go:embed skill/dropshelf-cli/SKILL.md
var skillMD []byte

// skillPatterns is the skill's first reference, the platform patterns: the short start for a page that
// knows its visitor, stores data or takes uploads. An agent opens it when the task needs it, where
// SKILL.md is read for every task. It is the text in commands, the same one the instance
// serves at /docs/platform-patterns.md; a test holds the two together. The dropshelf skill carries
// the one in MCP tools.
//
//go:embed skill/dropshelf-cli/references/platform-patterns.md
var skillPatterns []byte

// skillMigrateClaude is how a Claude artifact is moved into a drop, and skillMigrateDash the script its
// dashboards need here, which an agent copies into the drop.
//
//go:embed skill/dropshelf-cli/references/migrate-claude.md
var skillMigrateClaude []byte

//go:embed skill/dropshelf-cli/references/migrate-claude-dash.js
var skillMigrateDash []byte

// A skillRef is a file of the skill beside SKILL.md: Path inside the skill's folder, with forward
// slashes, and Name as dropshelf skills show takes it.
type skillRef struct {
	Name, Path string
	Body       []byte
}

// skillRefs are the skill's references, in the order they are written.
var skillRefs = []skillRef{
	{Name: "platform-patterns", Path: "references/platform-patterns.md", Body: skillPatterns},
	{Name: "migrate-claude", Path: "references/migrate-claude.md", Body: skillMigrateClaude},
	{Name: "migrate-claude-dash", Path: "references/migrate-claude-dash.js", Body: skillMigrateDash},
}

// skillName is the skill's name, its folder's name in every agent's skills directory.
const skillName = "dropshelf-cli"
