package main

import (
	"fmt"
	"os"
	"strings"
)

const (
	agentRoleEnv      = "CYBER_AGENT_ROLE"
	agentRoleBench    = "benchmark"
	agentRoleEmbedded = "embedded"
)

// agentRole is the explicit role contract composed by the scan node. The
// default benchmark role includes the benchmark identity and OKF reporting;
// an embedded host sets "embedded" to own the role contract and reporting path
// itself. This is separate from the tool-name exclude list.
func agentRole() (string, error) {
	role := strings.ToLower(strings.TrimSpace(os.Getenv(agentRoleEnv)))
	if role == "" {
		return agentRoleBench, nil
	}
	switch role {
	case agentRoleBench, agentRoleEmbedded:
		return role, nil
	default:
		return "", fmt.Errorf("%s must be %q or %q, got %q", agentRoleEnv, agentRoleBench, agentRoleEmbedded, role)
	}
}

func embeddedAgentRole() (bool, error) {
	role, err := agentRole()
	if err != nil {
		return false, err
	}
	return role == agentRoleEmbedded, nil
}
