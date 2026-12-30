// Package sakertime contributes Saker's authoritative clock as a native agent
// tool. The tool is read-only and parameterless: it runs the Saker CLI's
// `time` verb, which reads the control plane's GET /api/time handler. One
// project therefore has one clock for the commander, the executors and the
// console; the tool never starts timers, sets deadlines or writes the ledger.
package sakertime

import (
	"github.com/chainreactors/cyber/core/extension"
	coretool "github.com/chainreactors/cyber/core/tool"
)

// Extension registers the native saker_time tool. It owns no resources and is
// safe to compose in any session-bearing profile. Load does not require a Saker
// environment; a mounted tool only fails explicitly when the turn's ToolEnv
// has no SAKER_BIN, so a non-Saker session gets an error instead of a guessed
// local clock.
type Extension struct{}

// New constructs the Saker native clock tool extension.
func New() *Extension { return &Extension{} }

// Load registers saker_time in the ordinary tool registry used by agent
// sessions.
func (e *Extension) Load(scope *extension.Scope) error {
	return extension.Add[coretool.Tool](scope, newTimeTool(defaultCommandRunner, defaultTimeout))
}

var _ extension.Extension = (*Extension)(nil)
