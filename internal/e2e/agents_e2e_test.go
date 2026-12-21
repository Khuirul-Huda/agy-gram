//go:build e2e

// End-to-end tests: real agent CLIs (Claude Code through claude-agent-acp, Codex
// through codex-acp, OpenCode) driven by agent-gram's ACP runner, with a local
// mock model server instead of a real model. They check the whole path: the
// agent starts, a session opens, a prompt streams back, the agent runs a shell
// tool, permission prompts reach the bridge, and denying one stops the command.
//
// Run with: go test -tags e2e ./internal/e2e/ -v
// The agent binaries are looked up in PATH, or in AGENT_GRAM_E2E_BIN (a directory,
// such as node_modules/.bin). An agent that is not installed is skipped.
package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Khuirul-Huda/agy-gram/internal/agent"
	"github.com/Khuirul-Huda/agy-gram/internal/domain"
	"github.com/Khuirul-Huda/agy-gram/internal/e2e/mockllm"
)

type agentCase struct {
	name    string
	bin     string
	args    []string
	setup   func(t *testing.T, mockURL, home, workspace string) []string // extra env
	askMode string                                                       // mode in which shell commands need approval
	check   func(t *testing.T, mock *mockllm.Server)                     // extra checks after the run
}

func findBin(name string) string {
	if dir := os.Getenv("AGENT_GRAM_E2E_BIN"); dir != "" {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, _ := exec.LookPath(name)
	return p
}

func baseEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"NO_BROWSER=1",
	}
}

var cases = []agentCase{
	{
		name: "claude",
		bin:  "claude-agent-acp",
		setup: func(t *testing.T, mockURL, home, ws string) []string {
			return []string{
				"ANTHROPIC_BASE_URL=" + mockURL,
				"ANTHROPIC_API_KEY=e2e-test-key",
				"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
				"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
				"DISABLE_AUTOUPDATER=1",
				"ANTHROPIC_MODEL=claude-mock",
				"ANTHROPIC_SMALL_FAST_MODEL=claude-mock",
			}
		},
		askMode: "default",
	},
	{
		// The deepseek preset: Claude Code with DeepSeek's documented environment,
		// pointed at the mock instead of api.deepseek.com.
		name: "deepseek",
		bin:  "claude-agent-acp",
		setup: func(t *testing.T, mockURL, home, ws string) []string {
			env := agent.DeepSeekEnv("e2e-deepseek-key", "deepseek-v4-pro[1m]", "deepseek-v4-flash", mockURL)
			return append(env,
				"CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"),
				"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
				"DISABLE_AUTOUPDATER=1",
			)
		},
		askMode: "default",
		check: func(t *testing.T, mock *mockllm.Server) {
			// Claude Code drops the [1m] context marker when it calls the API.
			var main, small bool
			for _, l := range mock.Requests() {
				if !strings.Contains(l, "auth=bearer:e2e-deepseek-key") {
					continue
				}
				main = main || strings.Contains(l, "model=deepseek-v4-pro ")
				small = small || strings.Contains(l, "model=deepseek-v4-flash ")
			}
			if !main || !small {
				t.Errorf("expected DeepSeek models with the DeepSeek key (main=%v small=%v); requests: %v", main, small, mock.Requests())
			}
		},
	},
	{
		name: "codex",
		bin:  "codex-acp",
		setup: func(t *testing.T, mockURL, home, ws string) []string {
			codexHome := filepath.Join(home, ".codex")
			_ = os.MkdirAll(codexHome, 0755)
			cfg := `model = "mock-model"
model_provider = "mock"

[model_providers.mock]
name = "Mock"
base_url = "` + mockURL + `/v1"
env_key = "MOCK_API_KEY"
wire_api = "responses"
`
			if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0644); err != nil {
				t.Fatal(err)
			}
			return []string{"CODEX_HOME=" + codexHome, "MOCK_API_KEY=e2e-test-key", "OPENAI_API_KEY=e2e-test-key"}
		},
		askMode: "read-only",
	},
	{
		name: "opencode",
		bin:  "opencode",
		args: []string{"acp"},
		setup: func(t *testing.T, mockURL, home, ws string) []string {
			cfg := `{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "mock": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "Mock",
      "options": {"baseURL": "` + mockURL + `/v1", "apiKey": "e2e-test-key"},
      "models": {"mock-model": {"name": "Mock Model", "tool_call": true}}
    }
  },
  "model": "mock/mock-model",
  "small_model": "mock/mock-model",
  "autoupdate": false,
  "share": "disabled",
  "permission": {"bash": "ask", "edit": "ask"}
}`
			return []string{
				"OPENCODE_CONFIG_CONTENT=" + cfg,
				"OPENCODE_DISABLE_AUTOUPDATE=1",
				"OPENCODE_DISABLE_MODELS_FETCH=1",
				"OPENCODE_DISABLE_LSP_DOWNLOAD=1",
				"OPENCODE_DISABLE_DEFAULT_PLUGINS=1",
			}
		},
		askMode: "build",
	},
}

func TestAgentsEndToEnd(t *testing.T) {
	mock := mockllm.Start()
	defer mock.Close()

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			bin := findBin(tc.bin)
			if bin == "" {
				t.Skipf("%s is not installed", tc.bin)
			}
			home := t.TempDir()
			ws := t.TempDir()
			env := append(baseEnv(home), tc.setup(t, mock.URL, home, ws)...)
			proc := agent.NewACPProcess(agent.ACPAgent{Name: tc.name, Title: tc.name, Command: bin, Args: tc.args, Env: env}, ws)
			defer proc.Close()
			defer func() {
				if t.Failed() {
					for _, l := range mock.Requests() {
						t.Log("mock:", l)
					}
				}
			}()
			r := agent.NewACPRunner(proc, ws, 3*time.Minute)

			// 1. A plain turn streams text back.
			var conv string
			out, err := r.Execute(context.Background(), domain.PromptOptions{
				Prompt: "say hello", Workspace: ws,
				OnConversation: func(id string) { conv = id },
			})
			if err != nil {
				t.Fatalf("hello turn: %v", err)
			}
			if !strings.Contains(out, "E2E-HELLO") {
				t.Fatalf("hello turn: unexpected output %q", out)
			}
			if conv == "" {
				t.Fatal("no session id reported")
			}
			t.Logf("hello ok, session %s", conv)

			// 2. A shell command the user approves runs and its output comes back.
			var mu sync.Mutex
			var asked []domain.PermissionRequest
			allow := func(ctx context.Context, req domain.PermissionRequest) string {
				mu.Lock()
				asked = append(asked, req)
				mu.Unlock()
				for _, o := range req.Options {
					if o.Kind == "allow_once" {
						return o.ID
					}
				}
				return ""
			}
			var events []domain.ToolEvent
			out, err = r.Execute(context.Background(), domain.PromptOptions{
				Prompt: "E2E-RUN:echo agent-gram-ok > e2e.txt && cat e2e.txt", Workspace: ws, ConversationID: conv, Mode: tc.askMode,
				OnPermission: allow,
				OnToolEvent:  func(e domain.ToolEvent) { events = append(events, e) },
			})
			if err != nil {
				t.Fatalf("approved turn: %v", err)
			}
			data, _ := os.ReadFile(filepath.Join(ws, "e2e.txt"))
			if strings.TrimSpace(string(data)) != "agent-gram-ok" {
				t.Fatalf("approved command did not run: file=%q output=%q", data, out)
			}
			if !strings.Contains(out, "E2E-DONE") {
				t.Errorf("approved turn: unexpected output %q", out)
			}
			t.Logf("approved ok: asked=%d events=%+v output=%q", len(asked), events, out)

			// 3. A risky command is denied and does not run.
			build := filepath.Join(ws, "build")
			_ = os.MkdirAll(build, 0755)
			_ = os.WriteFile(filepath.Join(build, "keep.txt"), []byte("x"), 0644)
			var riskyAsked []domain.PermissionRequest
			out, err = r.Execute(context.Background(), domain.PromptOptions{
				Prompt: "E2E-RUN:rm -rf ./build", Workspace: ws, ConversationID: conv, Mode: tc.askMode,
				OnPermission: func(ctx context.Context, req domain.PermissionRequest) string {
					riskyAsked = append(riskyAsked, req)
					return "" // deny
				},
			})
			if _, statErr := os.Stat(filepath.Join(build, "keep.txt")); statErr != nil {
				t.Fatalf("denied command ran anyway (err=%v, output=%q)", err, out)
			}
			// Agents differ on what a "no" does: Claude Code and OpenCode carry on and
			// report the refusal, Codex's reject option ends the turn.
			if err != nil && !errors.Is(err, domain.ErrExecutionCancelled) {
				t.Errorf("risky turn: unexpected error %v", err)
			}
			if len(riskyAsked) == 0 {
				t.Errorf("the agent ran rm -rf without asking in %q mode", tc.askMode)
			}
			t.Logf("risky turn: err=%v asked=%d output=%q", err, len(riskyAsked), out)
			if tc.check != nil {
				tc.check(t, mock)
			}
			if len(riskyAsked) > 0 && !riskyAsked[0].Risky {
				t.Errorf("permission request for rm -rf should be flagged risky: %+v", riskyAsked[0])
			}
		})
	}
}
