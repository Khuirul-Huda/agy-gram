package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CommandGuard flags shell commands that are likely to destroy data or take the host down.
//
// It is a second line of defence. The first line is agy's own permission system
// (no --dangerously-skip-permissions by default, and the ACP permission prompt).
// The guard normalises the command first, so quoting tricks such as r”m or
// "rm" do not slip past it, and then checks each shell segment on its own.
type CommandGuard struct {
	protectedPaths []string
}

// NewCommandGuard creates a guard. Any command that mentions one of protectedPaths is treated as risky.
func NewCommandGuard(protectedPaths []string) *CommandGuard {
	home, _ := os.UserHomeDir()
	var cleaned []string
	for _, p := range protectedPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		cleaned = append(cleaned, strings.ToLower(p))
		// A command or an agent's request may name the same place either way:
		// ~/.ssh and /home/me/.ssh.
		if home != "" {
			if strings.HasPrefix(p, "~/") {
				cleaned = append(cleaned, strings.ToLower(filepath.Join(home, p[2:])))
			} else if strings.HasPrefix(p, home+"/") {
				cleaned = append(cleaned, strings.ToLower("~/"+strings.TrimPrefix(p, home+"/")))
			}
		}
	}
	return &CommandGuard{protectedPaths: cleaned}
}

var defaultGuard = NewCommandGuard(nil)

// IsCommandRisky checks a command against the built-in rules, without protected paths.
func IsCommandRisky(cmd string) (bool, string) {
	return defaultGuard.Check(cmd)
}

// wrapperCommands are skipped when looking for the real program of a segment.
var wrapperCommands = map[string]bool{
	"sudo": true, "doas": true, "env": true, "nohup": true, "nice": true, "ionice": true,
	"time": true, "timeout": true, "command": true, "builtin": true, "exec": true,
	"xargs": true, "busybox": true, "stdbuf": true, "setsid": true, "chroot": true,
	"watch": true, "strace": true, "unbuffer": true, "then": true, "do": true, "else": true,
}

var (
	reSegmentSplit   = regexp.MustCompile(`;|&&|\|\||\||&|\n|\$\(|\(|\)|` + "`" + `|\{|\}`)
	reEnvAssign      = regexp.MustCompile(`^[a-z_][a-z0-9_]*=`)
	rePipeToShell    = regexp.MustCompile(`\b(curl|wget|fetch|nc|ncat)\b[^|]*\|\s*(sudo\s+)?(ba|z|da|k|fi)?sh\b`)
	rePipeToInterp   = regexp.MustCompile(`\b(curl|wget)\b[^|]*\|\s*(sudo\s+)?(python[0-9.]*|perl|ruby|node)\b`)
	reShellFromNet   = regexp.MustCompile(`\b(ba|z|da)?sh\s+(-c\s+)?<?\s*\$?\(\s*(curl|wget)\b`)
	reForkBomb       = regexp.MustCompile(`([a-z_:][a-z0-9_:]*)\s*\(\)\s*\{\s*([a-z_:][a-z0-9_:]*)\s*\|\s*([a-z_:][a-z0-9_:]*)\s*&`)
	reBlockDevice    = regexp.MustCompile(`>\s*/dev/(sd|hd|vd|xvd|nvme|mmcblk|disk)`)
	reInlineInterp   = regexp.MustCompile(`\b(python[0-9.]*|perl|ruby|node|php|deno|bun)\s+(-[a-z]+\s+)*(-c|-e|-r|--eval)\s`)
	reDynamicProgram = regexp.MustCompile(`(^|[;&|]\s*)(\$\(|` + "`" + `)`)
	reSQLClient      = regexp.MustCompile(`\b(psql|mysql|mariadb|sqlite3|sqlcmd|duckdb|clickhouse-client|mongosh)\b`)
	reDestructiveSQL = regexp.MustCompile(`\b(drop\s+(database|table|schema)|truncate\s+table)\b`)
	reDestructiveAPI = regexp.MustCompile(`rmtree|os\.remove|os\.unlink|os\.rmdir|removedirs|unlink|rmsync|rmdirsync|fs\.rm|os\.system|subprocess|child_process|execsync|spawnsync|popen|file\.delete|fileutils\.rm|system\(|exec\(|shutil`)
)

// Check reports whether cmd is risky and a short reason.
func (g *CommandGuard) Check(cmd string) (bool, string) {
	norm := normalizeCommand(cmd)
	if norm == "" {
		return false, ""
	}

	for _, p := range g.protectedPaths {
		if strings.Contains(norm, p) {
			return true, "touches protected path " + p
		}
	}

	switch {
	case rePipeToShell.MatchString(norm), rePipeToInterp.MatchString(norm), reShellFromNet.MatchString(norm):
		return true, "pipes a download into a shell"
	case isForkBomb(norm):
		return true, "fork bomb"
	case reBlockDevice.MatchString(norm):
		return true, "writes to a raw disk device"
	case reDynamicProgram.MatchString(norm):
		// $(...) or `...` as the program hides what actually runs.
		return true, "runs a command built at run time"
	case reSQLClient.MatchString(norm) && reDestructiveSQL.MatchString(norm):
		return true, "drops or truncates database tables"
	}

	// Inline interpreter code is checked on the whole string, because the code
	// itself contains parentheses and semicolons that the segment split would cut.
	if loc := reInlineInterp.FindStringIndex(norm); loc != nil && reDestructiveAPI.MatchString(norm[loc[1]:]) {
		return true, "inline script that deletes files or runs commands"
	}

	for _, seg := range reSegmentSplit.Split(norm, -1) {
		if ok, reason := checkSegment(strings.Fields(seg)); ok {
			return true, reason
		}
	}
	return false, ""
}

// normalizeCommand lowercases the command and removes quoting and escapes,
// so r”m, "rm" and r\m all become rm.
func normalizeCommand(cmd string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(cmd) {
		switch r {
		case '\'', '"', '\\':
			continue
		case '\t', '\r':
			sb.WriteRune(' ')
		default:
			sb.WriteRune(r)
		}
	}
	return strings.ToLower(sb.String())
}

func isForkBomb(norm string) bool {
	if strings.Contains(strings.ReplaceAll(norm, " ", ""), ":(){:|:&};:") {
		return true
	}
	m := reForkBomb.FindStringSubmatch(norm)
	return m != nil && m[1] == m[2] && m[2] == m[3]
}

// programAndArgs drops wrappers (sudo, env, xargs ...) and VAR=value prefixes and
// strips any directory from the program, so /usr/bin/rm becomes rm.
func programAndArgs(fields []string) (string, []string) {
	i := 0
	for i < len(fields) {
		f := fields[i]
		if reEnvAssign.MatchString(f) {
			i++
			continue
		}
		base := filepath.Base(f)
		if wrapperCommands[base] {
			i++
			// skip the wrapper's own flags, e.g. sudo -u root, timeout 10
			for i < len(fields) && (strings.HasPrefix(fields[i], "-") || isDuration(fields[i])) {
				i++
			}
			continue
		}
		return base, fields[i+1:]
	}
	return "", nil
}

func isDuration(s string) bool {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && r != '.' && r != 's' && r != 'm' && r != 'h' {
			return false
		}
	}
	return true
}

// hasShortFlag reports whether a short flag group such as -rf contains one of letters.
// Commands are lowercased before this runs, so letters must be lowercase.
func hasShortFlag(args []string, letters string) bool {
	for _, a := range args {
		if len(a) > 1 && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], letters) {
			return true
		}
	}
	return false
}

func hasArg(args []string, values ...string) bool {
	for _, a := range args {
		for _, v := range values {
			if a == v || strings.HasPrefix(a, v+"=") {
				return true
			}
		}
	}
	return false
}

func touchesWidePath(args []string) bool {
	for _, a := range args {
		switch a {
		case "/", "/*", "~", "~/", "$home", "/home", "/etc", "/usr", "/var":
			return true
		}
	}
	return false
}

func checkSegment(fields []string) (bool, string) {
	prog, args := programAndArgs(fields)
	if prog == "" {
		return false, ""
	}

	switch {
	case prog == "rm":
		if hasShortFlag(args, "rf") || hasArg(args, "--recursive", "--force", "--no-preserve-root") {
			return true, "rm with recursive or force flags"
		}
	case prog == "find":
		if hasArg(args, "-delete") {
			return true, "find -delete"
		}
		for i, a := range args {
			if (a == "-exec" || a == "-execdir" || a == "-ok") && i+1 < len(args) {
				if p := filepath.Base(args[i+1]); p == "rm" || p == "shred" || p == "unlink" {
					return true, "find -exec " + p
				}
			}
		}
	case prog == "shred", prog == "wipefs", prog == "sfdisk", prog == "fdisk", prog == "parted",
		prog == "tune2fs", prog == "mkswap", prog == "blkdiscard":
		return true, prog + " can destroy disk data"
	case strings.HasPrefix(prog, "mkfs"):
		return true, "mkfs formats a filesystem"
	case prog == "dd":
		for _, a := range args {
			if strings.HasPrefix(a, "of=") {
				return true, "dd writing with of="
			}
		}
	case prog == "shutdown", prog == "reboot", prog == "poweroff", prog == "halt":
		return true, prog + " stops the host"
	case prog == "init", prog == "telinit":
		if hasArg(args, "0", "6") {
			return true, "init runlevel change"
		}
	case prog == "systemctl":
		if hasArg(args, "poweroff", "reboot", "halt", "kexec", "rescue", "emergency") {
			return true, "systemctl power action"
		}
	case prog == "ufw":
		if hasArg(args, "disable", "reset") {
			return true, "ufw disable or reset"
		}
	case prog == "iptables", prog == "ip6tables":
		if hasShortFlag(args, "f") || hasArg(args, "--flush") {
			return true, "firewall flush"
		}
	case prog == "nft":
		if hasArg(args, "flush") {
			return true, "firewall flush"
		}
	case prog == "chmod":
		if (hasShortFlag(args, "r") || hasArg(args, "--recursive")) && (touchesWidePath(args) || hasArg(args, "777", "000")) {
			return true, "recursive chmod on a wide path"
		}
		if hasArg(args, "777") && touchesWidePath(args) {
			return true, "chmod 777 on a system path"
		}
	case prog == "chown":
		if hasShortFlag(args, "r") || hasArg(args, "--recursive") {
			return true, "recursive chown"
		}
	case prog == "git":
		if hasArg(args, "push") && (hasArg(args, "--force", "--force-with-lease", "--mirror", "--delete") || hasShortFlag(args, "f") || hasPlusRefspec(args)) {
			return true, "git force push"
		}
		if hasArg(args, "reset") && hasArg(args, "--hard") {
			return true, "git reset --hard discards work"
		}
		if hasArg(args, "clean") && hasShortFlag(args, "fdx") {
			return true, "git clean deletes untracked files"
		}
	case prog == "truncate":
		return true, "truncate empties files"
	case prog == "rsync":
		for _, a := range args {
			if strings.HasPrefix(a, "--delete") {
				return true, "rsync --delete removes files at the destination"
			}
		}
	case prog == "docker", prog == "podman":
		if hasArg(args, "prune") || (hasArg(args, "volume") && hasArg(args, "rm")) {
			return true, prog + " prune or volume removal"
		}
	case prog == "kubectl":
		if hasArg(args, "delete") {
			return true, "kubectl delete"
		}
	case prog == "helm":
		if hasArg(args, "uninstall", "delete") {
			return true, "helm uninstall"
		}
	case prog == "crontab":
		if hasShortFlag(args, "r") {
			return true, "crontab -r removes all jobs"
		}
	case prog == "userdel", prog == "deluser", prog == "passwd":
		return true, prog + " changes system accounts"
	case prog == "sh", prog == "bash", prog == "zsh", prog == "dash", prog == "ksh", prog == "fish":
		// -c, or a flag group holding c such as -lc or -ec (bash -lc 'rm -rf x').
		for i, a := range args {
			if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsRune(a[1:], 'c') {
				return checkSegment(args[i+1:])
			}
		}
	case prog == "eval":
		return checkSegment(args)
	}
	return false, ""
}

// hasPlusRefspec reports a git push refspec like +main, which forces the update.
func hasPlusRefspec(args []string) bool {
	for _, a := range args {
		if len(a) > 1 && a[0] == '+' {
			return true
		}
	}
	return false
}
