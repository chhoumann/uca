<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/hero-dark.svg">
    <img src="assets/hero-light.svg" width="100%" alt="uca, drawn as four parallel lanes: copilot, opencode, codex, and claude enter at their old versions and leave at the latest">
  </picture>
</p>

`uca` updates every coding-agent CLI on your machine with one command. It finds what you have installed, runs each agent's own update method in parallel, and shows which versions changed.

```bash
brew install chhoumann/tap/uca
```

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/demo-dark.svg">
  <img src="assets/demo-light.svg" width="100%" alt="Terminal output. uca --check lists codex, opencode, and copilot as outdated. uca then updates claude, codex, opencode, and copilot in parallel and leaves gemini and aider unchanged.">
</picture>

## Install

Homebrew is the command above. With Go 1.26 or later:

```bash
go install github.com/chhoumann/uca/cmd/uca@latest
```

Or download a [macOS or Linux binary](https://github.com/chhoumann/uca/releases/latest).

## Use

```bash
uca                       # update everything that is installed
uca --check               # show what is outdated, change nothing
uca --dry-run             # show the commands that would run, change nothing
uca --only claude,codex   # update just these
uca --skip aider          # update all but this
uca --explain --dry-run   # show how each agent was detected
```

When an update fails, the others carry on. `uca` prints the line that names the problem, a hint, and the command to run by hand. Add `-v` for full output.

## Supported agents

| Agent | Updated with |
| --- | --- |
| `aider` | uv or pip: `aider-chat` |
| `amp` | `amp update` |
| `antigravity` | `agy update` |
| `claude` | `claude update` |
| `cline` | node: `cline`, or the VS Code extension |
| `codex` | node: `@openai/codex` |
| `copilot` | Homebrew: `copilot-cli`, or node: `@github/copilot` |
| `cursor` | `agent update` or `cursor-agent update` |
| `droid` | node: `droid`, or `droid update` |
| `gemini` | node: `@google/gemini-cli` |
| `grok` | node: `@xai-official/grok`, or `grok update` |
| `muse` | the Muse launcher's own updater |
| `omp` | `omp update`, Homebrew: `omp`, or bun: `@oh-my-pi/pi-coding-agent` |
| `opencode` | node: `opencode-ai` or `@opencode/cli` |
| `opencode2` | node: `@opencode/cli`, or `@opencode-ai/cli@beta` if that is what you have |
| `pi` | node: `@earendil-works/pi-coding-agent` |
| `roocode` | the VS Code extension |

"node" means whichever of npm, pnpm, yarn, or bun installed the package. If `opencode` and `opencode2` come from the same package, it is installed once. `--only` and `--skip` also accept `agent` for `cursor` and `agy` for `antigravity`.

Missing one? [Add it in a config file](#add-your-own-agent).

## How it works

- **It uses the installer you used.** `uca` checks global bin directories and package lists to find out which package manager owns each agent. An agent it cannot place is reported as `manual` and left alone.
- **It batches.** Agents that share a node package manager go into one install command. If that fails, each is retried on its own, so one broken package does not block the rest.
- **It skips what is current.** Node packages and VS Code extensions already at the latest version are not reinstalled. Use `--force` to run the update anyway. Homebrew, uv, pip, and agents that update themselves always run.
- **It never runs two updates through one package manager at once.** Everything else runs in parallel.

`--check` can look up the latest version for node packages, Homebrew formulas, and VS Code extensions. Agents that update themselves, and uv and pip packages, show as `unknown`.

## Options

| Option | What it does |
| --- | --- |
| `--check` | show which agents are outdated, change nothing |
| `-n`, `--dry-run` | show the commands that would run, change nothing |
| `--only LIST` | only these agents, comma-separated |
| `--skip LIST` | every agent except these |
| `-f`, `--force` | run updates even when already at the latest version |
| `-p`, `--parallel` | update agents in parallel (default) |
| `--serial` | update agents one at a time |
| `--safe` | like `--serial`, unless `--concurrency` is set |
| `--concurrency N` | run at most N updates at once (default `0`, no limit) |
| `--timeout DURATION` | stop an update after this long (default `15m`, `0` for no limit) |
| `--explain` | also show how each agent was detected |
| `-v`, `--verbose` | show the output of every update command |
| `-q`, `--quiet` | print the summary only |
| `--json` | print machine-readable JSON |
| `--version` | print the version |
| `-h`, `--help` | print help |

### Environment

Options on the command line win over these.

| Variable | What it does |
| --- | --- |
| `UCA_ONLY`, `UCA_SKIP` | default agent lists |
| `UCA_SERIAL`, `UCA_SAFE` | set to `1` to turn the option on |
| `UCA_CONCURRENCY`, `UCA_TIMEOUT` | default values |
| `UCA_CONFIG` | path to the config file |
| `UCA_NO_REGISTRY_HTTP` | set to `1` to look up versions through package-manager CLIs instead of HTTP |
| `UCA_NO_VERSION_CACHE` | set to `1` to stop caching installed versions |
| `NO_COLOR` | set to disable color |

## Scripting

Exit codes:

| Code | Meaning |
| --- | --- |
| `0` | success; with `--check`, nothing is outdated |
| `1` | an update failed, or JSON could not be written |
| `2` | invalid option, argument, or config, or no agent matched because of an unknown name |
| `10` | `--check` found outdated agents |
| `130` | interrupted |

```console
$ uca --check --json --only codex
{
  "agents": [
    {
      "name": "codex",
      "method": "npm",
      "state": "outdated",
      "current": "codex-cli 0.178.1",
      "latest": "0.179.0",
      "explain": "npm global bin has codex; updating package @openai/codex via npm"
    }
  ],
  "summary": {
    "outdated": 1
  }
}
```

| JSON | `uca --json`, `uca --dry-run --json` | `uca --check --json` |
| --- | --- | --- |
| Top level | `dryRun`, `agents`, `unknownNames`, `summary` | `agents`, `unknownNames`, `summary` |
| Each agent | `name`, `method`, `status`, `reason`, `before`, `after`, `durationSeconds`, `updateCmd`, `explain` | `name`, `method`, `state`, `current`, `latest`, `reason`, `explain` |
| `status` or `state` | `updated`, `unchanged`, `skipped`, `failed`, `dry-run`, `unknown` | `up-to-date`, `outdated`, `unknown`, `missing` |

Empty fields are left out. `name`, `status`, `state`, `durationSeconds`, `dryRun`, `agents`, and `summary` are always there.

Without `--json`, piped output is one plain line per agent, with no color or cursor movement.

## Add your own agent

Put this in `<user-config-dir>/uca/config.json`. That is `~/.config` on Linux and `~/Library/Application Support` on macOS.

```json
{
  "agents": [
    {
      "name": "mytool",
      "binary": "mytool",
      "versionCmd": ["mytool", "--version"],
      "strategies": [
        { "kind": "npm", "package": "mytool" },
        { "kind": "native", "command": ["mytool", "update"] }
      ]
    }
  ]
}
```

Strategies are tried in order. The first that matches your install is used.

| Kind | Needs |
| --- | --- |
| `native` | `command` |
| `npm`, `pnpm`, `yarn`, `bun` | `package`, and `binary` on the agent |
| `brew`, `uv`, `pip` | `package` |
| `vscode` | `extensionId` |

An agent with the same name as a built-in replaces it.

## Development

```bash
go build ./cmd/uca
go test -race ./...
UCA_TRACE=1 uca --check   # log every subprocess to stderr
```

## License

[MIT](LICENSE)
