<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/hero-dark.svg">
    <img src="assets/hero-light.svg" width="100%" alt="uca, drawn as four parallel lanes: copilot, opencode, codex, and claude enter at their old versions and leave at the new ones">
  </picture>
</p>

`uca` updates every coding-agent CLI on your machine with one command. It finds what you have installed, runs each agent's own update method in parallel, and shows which versions changed.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/demo-dark.svg">
  <img src="assets/demo-light.svg" width="100%" alt="Two terminals. uca --check lists seven outdated agents with their current and latest versions. uca then updates all seven at the same time in 4.5 seconds.">
</picture>

## Install

```bash
brew install chhoumann/tap/uca                      # Homebrew
go install github.com/chhoumann/uca/cmd/uca@latest  # Go 1.26 or later
```

Or download a binary for macOS or Linux from [Releases](https://github.com/chhoumann/uca/releases/latest).

## Use

```bash
uca                       # update everything that is installed
uca --check               # show what is outdated, change nothing
uca --dry-run             # show the commands that would run, change nothing
uca --only claude,codex   # update just these
uca --skip aider          # update all but this
```

If an update fails, the others carry on. You get the line that names the problem, a hint, and the command to run by hand:

```
✗ droid failed: permission
  cause    Error: EACCES: permission denied, mkdir '/usr/local/lib/node_modules/droid'
  hint     make the install directory writable, or reinstall without sudo
  command  npm install -g droid@latest
  details  uca -v --only droid
```

## How it works

- **It uses the installer you used.** `uca` looks at global bin directories and package lists to see which package manager owns each agent. An agent it cannot place is left alone.
- **It batches.** Agents that share a node package manager go into one install command. If that fails, each is retried on its own, so one broken package does not block the rest.
- **It stays out of its own way.** Different package managers run in parallel. The same one never runs twice at once.
- **It skips what is current**, when it can tell: packages from npm and bun, and VS Code extensions. Everything else always runs. `--force` updates the current ones anyway.

Run `uca --explain --dry-run` to see how each agent was found and what would run.

## Supported agents

Where a package is listed, `uca` updates it with whichever of npm, pnpm, yarn, or bun installed it.

| Agent | How it is updated |
| --- | --- |
| `aider` | `aider-chat` with uv or pip |
| `amp` | `amp update` |
| `antigravity`, `agy` | `agy update` |
| `claude` | `claude update` |
| `cline` | package `cline`, or the VS Code extension |
| `codex` | package `@openai/codex` |
| `copilot` | Homebrew `copilot-cli`, or package `@github/copilot` |
| `cursor`, `agent` | `agent update` or `cursor-agent update` |
| `droid` | package `droid`, or `droid update` |
| `gemini` | package `@google/gemini-cli` |
| `grok` | package `@xai-official/grok`, or `grok update` |
| `muse` | the Muse launcher's own updater |
| `omp` | `omp update`, Homebrew `omp`, or bun `@oh-my-pi/pi-coding-agent` |
| `opencode` | package `opencode-ai` or `@opencode/cli` |
| `opencode2` | package `@opencode/cli`, or the beta channel of `@opencode-ai/cli` |
| `pi` | package `@earendil-works/pi-coding-agent` |
| `roocode` | the VS Code extension |

`--check` shows `unknown` for agents that update themselves and for uv and pip packages. Their latest version cannot be looked up, but `uca` still updates them.

<details>
<summary><b>Add your own agent</b></summary>
<br>

Put this in `uca/config.json` in your config directory (`~/.config` on Linux, `~/Library/Application Support` on macOS):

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

Strategies are tried in order, and the first that matches your install is used.

- `native` needs `command`.
- `npm`, `pnpm`, `yarn`, and `bun` need `package`, and `binary` on the agent.
- `brew`, `uv`, and `pip` need `package`.
- `vscode` needs `extensionId`.

An agent with the same name as a built-in one replaces it.

</details>

## Reference

<details>
<summary><b>Options</b></summary>
<br>

```
Preview
      --check           show which agents are outdated, change nothing
  -n, --dry-run         show the commands that would run, change nothing

Select
      --only LIST       only these agents, comma-separated
      --skip LIST       every agent except these
  -f, --force           run updates even when already at the latest version

Run
  -p, --parallel        update agents in parallel (default)
      --serial          update agents one at a time
      --safe            one at a time, or N at a time with --concurrency N
      --concurrency N   run at most N updates at once (default 0, no limit)
      --timeout TIME    limit each update and lookup, or the whole run with
                        --check and --dry-run (default 0, no limit)

Output
      --explain         also show how each agent was found
  -v, --verbose         show the full output of every update command
  -q, --quiet           print only failures and the summary
      --json            print machine-readable JSON
      --version         print the version
  -h, --help            print this help
```

During updates, `--timeout` limits each update command on its own, and each version, installer, and registry lookup around it. With `--check` and `--dry-run` it limits the whole run.

- If a version or registry lookup runs out of time, the update still runs.
- If `uca` runs out of time finding out how an agent was installed, it does not guess. It skips that agent with the reason `timeout` and exits with code `1`. `--dry-run` and `--check` give the same reason, but it does not change their exit code.

</details>

<details>
<summary><b>Environment variables</b></summary>
<br>

Options on the command line win over these.

- `UCA_ONLY`, `UCA_SKIP`: default agent lists
- `UCA_SERIAL`, `UCA_SAFE`: set to `1` to turn the option on
- `UCA_CONCURRENCY`, `UCA_TIMEOUT`: default values
- `UCA_CONFIG`: path to the config file
- `UCA_NO_REGISTRY_HTTP`: set to `1` to look up latest versions with package-manager CLIs instead of HTTP
- `UCA_NO_VERSION_CACHE`: set to `1` to stop caching installed versions
- `NO_COLOR`: set to turn color off

</details>

<details>
<summary><b>Exit codes, JSON, and pipes</b></summary>
<br>

| Code | Meaning |
| --- | --- |
| `0` | success; with `--check`, nothing is outdated |
| `1` | an update failed or ran out of time, or JSON could not be written |
| `2` | bad option, argument, or config, or an unknown name left no agent selected |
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

With `--check`, `state` is `up-to-date`, `outdated`, `unknown`, or `missing`.

Without it, each agent has a `status` of `updated`, `unchanged`, `skipped`, `failed`, or `dry-run`, plus `before`, `after`, `durationSeconds`, and `updateCmd`. The report also has a top-level `dryRun`.

`reason` says why an agent was skipped or failed. Names that `uca` does not know are listed in `unknownNames`. Empty fields are left out.

Without `--json`, piped output is plain text: one line per agent, a short block for each failure, and a summary. It never contains color or cursor movement.

</details>

## Development

```bash
go build ./cmd/uca
go test -race ./...
UCA_TRACE=1 uca --check   # log every subprocess to stderr
```

## License

[MIT](LICENSE)
