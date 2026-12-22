package main

import (
	"log/slog"
	"os/exec"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/config"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
)

// buildAgents turns the configured agents into runner factories. Every ACP agent
// runs as one shared process; each topic gets its own session on it.
func buildAgents(cfg *config.Config, guard domain.CommandChecker) ([]domain.AgentInfo, map[string]agent.AgentFactory, func()) {
	presets := agent.Presets()
	var infos []domain.AgentInfo
	factories := map[string]agent.AgentFactory{}
	var procs []*agent.ACPProcess

	newAgyPrint := func() *agent.Runner {
		return agent.NewRunner(cfg.AgyBinPath, cfg.AgyWorkingDir, cfg.AgyTimeout,
			agent.WithSkipPermissions(cfg.AgySkipPermissions),
			agent.WithCommandGuard(guard, cfg.BlockRiskyCommands),
		)
	}

	for _, ac := range cfg.Agents {
		spec := presets[ac.Name]
		spec.Name = ac.Name
		if spec.Title == "" {
			spec.Title = ac.Name
		}
		switch ac.Name {
		case "agy":
			spec.Command = cfg.AgyBinPath
			spec.Kind = "agy-print"
			if cfg.AgyRunner == "acp" {
				spec.Kind = "acp"
			}
		case "copilot-print":
			spec.Kind = "copilot-print"
			spec.Title = "GitHub Copilot (plain)"
			spec.Command = cfg.CopilotBinPath
		case "deepseek":
			if cfg.DeepSeekAPIKey == "" {
				slog.Warn("Agent deepseek is enabled but DEEPSEEK_API_KEY is empty")
			}
			spec.Env = append(spec.Env, agent.DeepSeekEnv(cfg.DeepSeekAPIKey, cfg.DeepSeekModel, cfg.DeepSeekSmallModel, cfg.DeepSeekBaseURL)...)
		}
		if ac.Title != "" {
			spec.Title = ac.Title
		}
		if ac.Command != "" {
			spec.Command = ac.Command
		}
		if ac.HasArgs {
			spec.Args = ac.Args
		}
		spec.Env = append(spec.Env, ac.Env...)
		if spec.Kind == "" {
			spec.Kind = "acp"
		}

		if _, err := exec.LookPath(spec.Command); err != nil {
			slog.Warn("Agent command not found; the agent will fail until it is installed",
				"agent", spec.Name, "command", spec.Command, "install", spec.Install)
		}
		infos = append(infos, domain.AgentInfo{Name: spec.Name, Title: spec.Title})

		switch spec.Kind {
		case "agy-print":
			factories[spec.Name] = func() domain.AgentRunner { return newAgyPrint() }
		case "copilot-print":
			s := spec
			factories[spec.Name] = func() domain.AgentRunner {
				return agent.NewCopilotRunner(s.Command, cfg.CopilotWorkingDir, cfg.AgyTimeout)
			}
		default:
			proc := agent.NewACPProcess(spec.ACPAgent, cfg.AgyWorkingDir)
			procs = append(procs, proc)
			s := spec
			factories[spec.Name] = func() domain.AgentRunner {
				opts := []agent.ACPRunnerOption{
					agent.WithACPGuard(guard, cfg.BlockRiskyCommands),
					agent.WithPermissionTimeout(cfg.PermissionTimeout),
					agent.WithModeAliases(s.ModeAliases),
					agent.WithBridgeApproval(s.BridgeApprove...),
				}
				if s.Name == "agy" {
					opts = append(opts, agent.WithFallback(newAgyPrint())) // usage and models from the CLI
				}
				return agent.NewACPRunner(proc, cfg.AgyWorkingDir, cfg.AgyTimeout, opts...)
			}
		}
		slog.Info("Agent configured", "agent", spec.Name, "title", spec.Title, "kind", spec.Kind, "command", spec.Command)
	}

	closeAll := func() {
		for _, p := range procs {
			p.Close()
		}
	}
	return infos, factories, closeAll
}
