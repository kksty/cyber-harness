package main

import (
	"testing"

	agentsession "github.com/chainreactors/cyber/agent/session"
)

// The native clock tool is part of the default session profile, which both
// commander and executor sessions use. CYBER_EXCLUDE_TOOLS=sakertime removes
// only that model-facing tool; the ledger read tools stay installed.
func TestSakerTimeIsMountedAndExcludable(t *testing.T) {
	t.Setenv(excludeToolsEnv, "")
	_, runtime := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	if !hasTool(runtime, "saker_time") {
		t.Fatal("the default session profile does not expose saker_time")
	}

	t.Setenv(excludeToolsEnv, "sakertime")
	_, excluded := loadCyberScan(t, minimalConfig(&agentsession.Config{}))
	if hasTool(excluded, "saker_time") {
		t.Fatal("CYBER_EXCLUDE_TOOLS=sakertime still exposed saker_time")
	}
	if !hasTool(excluded, "saker_board") {
		t.Fatal("excluding sakertime removed an unrelated Saker read tool")
	}
}
