package main

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/chainreactors/cyber/agent"
	"github.com/chainreactors/cyber/agent/prompt"
	"github.com/chainreactors/cyber/core/extension"
	loopext "github.com/chainreactors/cyber/exts/agent"
	arsenalext "github.com/chainreactors/cyber/exts/arsenal"
	"github.com/chainreactors/cyber/exts/gateway"
	guardrailext "github.com/chainreactors/cyber/exts/guardrail"
	mcpext "github.com/chainreactors/cyber/exts/mcp"
	okfext "github.com/chainreactors/cyber/exts/okf"
	protonext "github.com/chainreactors/cyber/exts/proton"
	proxyext "github.com/chainreactors/cyber/exts/proxy"
	relayext "github.com/chainreactors/cyber/exts/relay"
	scannerext "github.com/chainreactors/cyber/exts/scanner"
	searchext "github.com/chainreactors/cyber/exts/search"
	subagentext "github.com/chainreactors/cyber/exts/subagent"
	terminalext "github.com/chainreactors/cyber/exts/terminal"
	cfg "github.com/chainreactors/cyber/pkg/config"
	harness "github.com/chainreactors/cyber/pkg/harness"
	"github.com/chainreactors/cyber/tools/katana"
	"github.com/chainreactors/cyber/tools/scan"
)

// extensions returns the product's extensions in load order. Gateway binds
// configuration to the existing owners before their consumers are loaded.
func extensions(config appConfig, loop agent.Loop, workDir string, proxy *proxyext.Extension, guardrailConfig guardrailext.Config) ([]extension.Extension, error) {
	config.DataDir = cfg.ResolveDataDir(config.DataDir)
	config.Scanner.Resources.CacheDir = filepath.Join(config.DataDir, "cache")

	bundle, err := EmbeddedBundle()
	if err != nil {
		return nil, err
	}
	arsenal, err := arsenalext.New(filepath.Join(config.DataDir, "arsenal"), ToolSpec.ManagerOption(bundle))
	if err != nil {
		return nil, err
	}
	childEnv := map[string]string{"PATH": arsenal.BinPath() + string(os.PathListSeparator) + os.Getenv("PATH")}

	extensions, err := harness.BaseExtensions(harness.BaseConfig{
		Guardrail:  guardrailConfig,
		Directory:  workDir,
		SkillPaths: config.CLISkillPaths,
		Terminal:   terminalext.Config{Environment: childEnv},
		Provider:   config.Provider,
		Logger:     config.Logger,
		Egress:     proxy,
	})
	if err != nil {
		return nil, err
	}
	discovery, passive := discoveryExtensions(config)
	search := searchext.New(searchext.Options{TavilyKeys: config.TavilyKeys})
	// Relay is a capability of its own: gateway creates its client, and the
	// extension after gateway exposes it only when gateway.relay is set.
	relay := relayext.New()
	bindings := append(passive.Gateway(config.Recon.Service), proxy.Gateway(config.ProxyService), relay.Gateway())
	bindings = append(bindings, search.Gateway()...)
	extensions = append(extensions, gateway.New(config.Gateway, bindings...), relay)
	// The loop installation publishes agent.Loop, so it precedes every
	// extension that runs against one.
	embeddedRole, err := embeddedAgentRole()
	if err != nil {
		return nil, err
	}
	// An embedded host owns the ledger and reports findings through its own
	// interface, so the benchmark-only OKF extension stays out of its surface.
	if !embeddedRole {
		extensions = append(extensions, okfext.New(prompt.MainSystem, scan.ScannerSystemTarget))
	}
	extensions = append(extensions, loopext.New(loop))
	// CYBER_EXCLUDE_TOOLS removes the model-facing subagent tool (profile.go
	// skips subagentext.NewTools). The Point itself is only dropped when no
	// engine extension is composed: the scan engines install scanner subagent
	// definitions and borrow the Subagent capability, so dropping it there would
	// break their composition rather than expose a tool.
	if !toolExcluded("subagent") || !config.SkipEngines {
		extensions = append(extensions, subagentext.New())
	}
	extensions = append(extensions, arsenal)

	if !config.SkipEngines {
		config.Scanner.Crawler = katana.Crawl
		// An embedded host supplies the role contract; the scanner extension
		// keeps the same tool surface but drops the benchmark prompt and skill.
		if embeddedRole {
			extensions = append(extensions, scannerext.NewTools(config.Scanner, workDir))
		} else {
			extensions = append(extensions, scannerext.New(config.Scanner, workDir))
		}
		extensions = append(extensions, protonext.New(protonext.Config{Directory: workDir}))

		extensions = append(extensions, discovery...)
	}
	if optionalToolEnabled(config.OptionalTools, "search") {
		extensions = append(extensions, search)
	}
	browser, err := browserExtension(config, workDir)
	if err != nil {
		return nil, err
	}
	if browser != nil {
		extensions = append(extensions, browser)
	}
	record, err := recordExtension(config, workDir)
	if err != nil {
		return nil, err
	}
	if record != nil {
		extensions = append(extensions, record)
	}
	// External MCP servers are operator configuration, not a distribution
	// capability: an empty section keeps the graph identical to a build that
	// never linked this extension.
	if len(config.MCP.MCPServers) > 0 {
		extensions = append(extensions, mcpext.New(config.MCP.MCPServers))
	}
	return extensions, nil
}

func optionalToolEnabled(selected []string, name string) bool {
	return len(selected) == 0 || slices.Contains(selected, name)
}
