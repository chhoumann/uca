// --help and usage errors.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/ui"
	"golang.org/x/term"
)

// stdoutStyle styles static output only when a terminal will display it.
func stdoutStyle() ui.Style {
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		return ui.Style{}
	}
	return ui.DetectStyle()
}

// printUsageError keeps the mistake on screen instead of scrolling it away
// under the full help text.
func printUsageError(err error) {
	fmt.Fprintf(os.Stderr, "uca: %v\nRun 'uca --help' for usage.\n", err)
}

// helpWidth is the narrowest terminal the help text is laid out for.
const helpWidth = 80

func printHelp(w io.Writer, style ui.Style) {
	names := []string{}
	for _, a := range agents.Default() {
		name := a.Name
		if len(a.Aliases) > 0 {
			name += " (or " + strings.Join(a.Aliases, ", ") + ")"
		}
		names = append(names, name)
	}
	h := func(text string) string { return style.Paint(ui.Bold, text) }
	fmt.Fprintf(w, `Update all your coding-agent CLIs with one command.

%s uca [options]

%s
      --check           show which agents are outdated, change nothing
  -n, --dry-run         show the commands that would run, change nothing

%s
      --only LIST       only these agents, comma-separated
      --skip LIST       every agent except these
  -f, --force           run updates even when already at the latest version

%s
  -p, --parallel        update agents in parallel (default)
      --serial          update agents one at a time
      --safe            one at a time, or N at a time with --concurrency N
      --concurrency N   run at most N updates at once (default 0, no limit)
      --timeout TIME    limit each update and lookup, or the whole run with
                        --check and --dry-run (default 0, no limit)

%s
      --explain         also show how each agent was found
  -v, --verbose         show the full output of every update command
  -q, --quiet           print only failures and the summary
      --json            print machine-readable JSON
      --version         print the version
  -h, --help            print this help

%s
  uca --only claude,codex   update two agents
  uca -n --explain          preview the plan and how it was made

%s
  %s

%s
  UCA_ONLY, UCA_SKIP, UCA_SERIAL, UCA_SAFE, UCA_CONCURRENCY, and UCA_TIMEOUT
  set defaults for the matching options. UCA_CONFIG names the config file
  (default <user-config-dir>/uca/config.json). NO_COLOR turns color off.

%s
  0 success, 1 an update failed or ran out of time, 2 bad option, config, or
  agent selection, 10 --check found outdated agents, 130 interrupted
`, h("Usage:"), h("Preview"), h("Select"), h("Run"), h("Output"), h("Examples"),
		h("Agents"), ui.Wrap(strings.Join(names, ", "), 2, helpWidth), h("Environment"), h("Exit codes"))
}
