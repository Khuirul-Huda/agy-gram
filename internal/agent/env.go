package agent

import (
	"os"
	"strings"
)

// childEnv is the environment for an agent process: the bot's own environment
// without the bridge's secrets (the Telegram token above all: an agent runs
// shell commands, and a prompt could ask it to print its environment), and,
// with stripProxy, without proxy settings.
func childEnv(stripProxy bool) []string {
	var env []string
	for _, e := range os.Environ() {
		upper := strings.ToUpper(e)
		if isBridgeSecret(upper) {
			continue
		}
		if stripProxy && (strings.HasPrefix(upper, "HTTP_PROXY=") || strings.HasPrefix(upper, "HTTPS_PROXY=") || strings.HasPrefix(upper, "ALL_PROXY=")) {
			continue
		}
		env = append(env, e)
	}
	return env
}

// isBridgeSecret reports environment entries that belong to the bridge, not to
// agents: everything TELEGRAM_*, and keys the bridge hands to one agent only
// (DEEPSEEK_API_KEY, AGENT_<NAME>_ENV).
func isBridgeSecret(upperEntry string) bool {
	name, _, _ := strings.Cut(upperEntry, "=")
	switch {
	case strings.HasPrefix(name, "TELEGRAM_"):
		return true
	case name == "DEEPSEEK_API_KEY":
		return true
	case strings.HasPrefix(name, "AGENT_") && strings.HasSuffix(name, "_ENV"):
		return true
	}
	return false
}
