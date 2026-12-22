// Update-failure classification and the npm ENOTEMPTY cleanup/retry heuristics.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/runner"
	"github.com/chhoumann/uca/internal/ui"
)

func setFailureResult(res *result, exitCode int, updateCmd []string, output string, timeout time.Duration) {
	output = withoutWarnings(ui.CleanText(output))
	res.Status = agents.StatusFailed
	res.FailedCmd = cmdString(updateCmd)
	res.Cause = failureCause(output)
	switch exitCode {
	case runner.ExitCodeTimeout:
		// The last line before a timeout is progress, not the problem.
		if !causeRe.MatchString(res.Cause) {
			res.Cause = ""
		}
		res.Reason = "timeout"
		if timeout > 0 {
			res.Hint = fmt.Sprintf("command timed out after %s; rerun with --timeout 0 or increase it", timeout.Round(time.Second))
		} else {
			res.Hint = "command timed out; rerun with a larger --timeout"
		}
	case runner.ExitCodeCanceled:
		res.Reason = agents.ReasonCanceled
		res.Hint = "interrupted; retry the update"
	default:
		res.Reason, res.Hint = classifyUpdateFailure(updateCmd, output)
		if res.Reason == "" {
			res.Reason = fmt.Sprintf("exit %d", exitCode)
		}
	}
	res.Explain = appendHint(res.Explain, res.Hint)
}

var (
	npmErrorPrefixRe = regexp.MustCompile(`^npm (?:error|ERR!) ?`)
	warningRe        = regexp.MustCompile(`(?i)^(?:npm )?warn(?:ing)?\b`)
	causeRe          = regexp.MustCompile(`(?i:\b(?:error|fatal|failed|failure|denied|refused|cannot|not found|timed out)\b)|\bE[A-Z]{4,}:`)
)

// withoutWarnings drops warning lines. Package managers print them around the
// real error in the same words ("npm warn cleanup Failed to remove ..."). Output
// that is nothing but warnings is all there is to go on, so it is kept.
func withoutWarnings(output string) string {
	var b strings.Builder
	for line := range strings.Lines(output) {
		if !warningRe.MatchString(strings.TrimSpace(line)) {
			b.WriteString(line)
		}
	}
	if strings.TrimSpace(b.String()) == "" {
		return output
	}
	return b.String()
}

// failureCause picks the one line of a failed command's output that says what
// went wrong: the first that reads like an error, else the last one printed.
// npm puts "npm error" on every line, so that prefix does not count.
func failureCause(output string) string {
	last := ""
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(npmErrorPrefixRe.ReplaceAllString(strings.TrimSpace(line), ""))
		if line == "" {
			continue
		}
		if causeRe.MatchString(line) {
			return line
		}
		last = line
	}
	return last
}

func classifyUpdateFailure(updateCmd []string, output string) (string, string) {
	lower := strings.ToLower(output)
	if strings.Contains(output, "TerminalQuotaError") ||
		strings.Contains(lower, "exhausted your capacity") ||
		strings.Contains(lower, "quota will reset") {
		return agents.ReasonQuota, "quota exceeded; retry later or update via npm (@google/gemini-cli)"
	}
	if isNpmGlobalMutate(updateCmd) && (strings.Contains(output, "ENOTEMPTY") ||
		strings.Contains(output, "errno -66") ||
		strings.Contains(lower, "directory not empty")) {
		return agents.ReasonNpmNotEmpty, "npm rename failed; remove the leftover temp directory under the global npm prefix, then retry"
	}
	if strings.Contains(lower, "eacces") || strings.Contains(lower, "eperm") || strings.Contains(lower, "permission denied") {
		return "permission", "make the install directory writable by your user, or reinstall the agent without sudo"
	}
	if strings.Contains(lower, "etimedout") ||
		strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "econnreset") ||
		strings.Contains(lower, "enotfound") ||
		strings.Contains(lower, "eai_again") ||
		strings.Contains(lower, "econnrefused") ||
		strings.Contains(lower, "socket hang up") {
		return "network", "check your connection, proxy, or VPN, then retry"
	}
	if strings.Contains(lower, "self signed certificate") ||
		strings.Contains(lower, "unable to get local issuer certificate") ||
		strings.Contains(lower, "cert has expired") ||
		strings.Contains(lower, "ssl routines") ||
		strings.Contains(lower, "tls") && strings.Contains(lower, "certificate") {
		return "tls", "check the certificate your proxy uses, or your system CA store"
	}
	if len(updateCmd) > 0 && updateCmd[0] == "brew" &&
		(strings.Contains(lower, "another active homebrew update process") ||
			strings.Contains(lower, "homebrew is already updating") ||
			strings.Contains(lower, "cannot install in homebrew prefix")) {
		return "brew busy", "wait for the other brew process to finish, then retry"
	}
	return "", ""
}

func appendHint(detail, hint string) string {
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return detail
	}
	if strings.TrimSpace(detail) == "" {
		return "hint: " + hint
	}
	return detail + "; hint: " + hint
}

func shouldRetryNpm(args []string, output string) bool {
	if !isNpmGlobalMutate(args) {
		return false
	}
	if strings.Contains(output, "ENOTEMPTY") {
		return true
	}
	if strings.Contains(output, "errno -66") {
		return true
	}
	if strings.Contains(strings.ToLower(output), "directory not empty") {
		return true
	}
	return false
}

func formatRetryOutput(first, cleanupMsg, second string) string {
	first = strings.TrimRight(first, "\n")
	cleanupMsg = strings.TrimSpace(cleanupMsg)
	second = strings.TrimSpace(second)
	if first == "" {
		return second
	}
	if second == "" {
		return first
	}
	if cleanupMsg != "" {
		return fmt.Sprintf("%s\n\n(uca) %s\n(uca) retrying npm after ENOTEMPTY\n%s", first, cleanupMsg, second)
	}
	return fmt.Sprintf("%s\n\n(uca) retrying npm after ENOTEMPTY\n%s", first, second)
}

func isNpmGlobalMutate(args []string) bool {
	if len(args) < 2 || args[0] != "npm" {
		return false
	}
	switch args[1] {
	case "install", "update":
		return true
	default:
		return false
	}
}

func cleanupNpmENotEmpty(output string) string {
	path, dest := extractNpmRenamePaths(output)
	if !isSafeNpmRenameTarget(path, dest) {
		return ""
	}
	if _, err := os.Stat(dest); err != nil {
		return ""
	}
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Sprintf("failed to remove stale npm temp dir %s: %v", dest, err)
	}
	return fmt.Sprintf("removed stale npm temp dir %s", dest)
}

func extractNpmRenamePaths(output string) (string, string) {
	var path string
	var dest string
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "npm error path "); ok {
			path = strings.TrimSpace(value)
		}
		if value, ok := strings.CutPrefix(line, "npm error dest "); ok {
			dest = strings.TrimSpace(value)
		}
	}
	if path != "" && dest != "" {
		return path, dest
	}
	for line := range strings.Lines(output) {
		_, rename, ok := strings.Cut(line, "rename '")
		if !ok {
			continue
		}
		src, rest, ok := strings.Cut(rename, "' -> '")
		if !ok {
			continue
		}
		if dst, _, ok := strings.Cut(rest, "'"); ok {
			return src, dst
		}
	}
	return path, dest
}

func isSafeNpmRenameTarget(path, dest string) bool {
	if path == "" || dest == "" {
		return false
	}
	if !filepath.IsAbs(dest) || !filepath.IsAbs(path) {
		return false
	}
	if filepath.Dir(path) != filepath.Dir(dest) {
		return false
	}
	base := filepath.Base(path)
	destBase := filepath.Base(dest)
	if destBase == "." || destBase == ".." || base == "." || base == ".." {
		return false
	}
	return strings.HasPrefix(destBase, "."+base)
}
