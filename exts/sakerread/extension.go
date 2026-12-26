// Package sakerread contributes Saker's read-only ledger CLI as native agent
// tools. Each tool maps one read verb to the session's own $SAKER_BIN and
// per-turn ToolEnv, so the model reads the ledger directly with the CLI's
// formatting and pagination trailer instead of spending a shell round-trip on
// the same command.
package sakerread

import (
	"github.com/chainreactors/cyber/core/extension"
	coretool "github.com/chainreactors/cyber/core/tool"
)

// Extension registers the Saker read-only verbs as model-facing tools, plus the
// local saker_help lookup when SAKER_READ_HELP=layered (which also switches all
// eight read tools to short resident descriptions). It owns no resources and is
// safe to compose in any session-bearing profile. The composition root
// decides whether to mount it (cmd/cyber-scan skips it for
// CYBER_EXCLUDE_TOOLS=sakerread); a mounted read tool only runs when the turn's
// ToolEnv carries SAKER_BIN, so a non-Saker session gets an explicit error
// instead of a guessed binary. saker_help itself never needs that environment.
type Extension struct{}

// New constructs the Saker read-only tools extension.
func New() *Extension { return &Extension{} }

// Load reads SAKER_READ_HELP once and builds the tool surface for that mode.
// The default (unset or any value other than "layered") keeps every tool's
// long description and mounts no saker_help. "layered" gives all eight read
// tools short resident descriptions and mounts saker_help for the full ones.
func (e *Extension) Load(scope *extension.Scope) error {
	return extension.Add[coretool.Tool](scope, newToolsForMode(defaultCommandRunner, defaultTimeout, currentReadHelpMode())...)
}

var _ extension.Extension = (*Extension)(nil)
