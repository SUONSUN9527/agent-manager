# Prebuilt test environments

CI runs on GitHub-hosted runners, which start clean every time. What the tests need on them is installed ahead of
time and stored as workflow artifacts, so a normal run restores it and installs nothing.

- [environments.yml](../../.github/workflows/environments.yml) builds the machines. `ci.yml` and `platforms.yml` call it first.
- [environments.py](environments.py) names the machines and layers, and decides whether a stored one can be reused.
- [layer.py](layer.py) packs what an installation added to a runner and restores it. WSL machines are exported and imported whole.

## When a machine is built

| Run | What happens |
| --- | --- |
| Pull request | Reuses the newest machines built on `main`. |
| Pull request that changes an install definition | Builds its own, for that run alone. |
| Push to `main` that changes an install definition | Builds the missing ones and leaves them for later runs. |
| Nightly `Platforms` run | Installs every machine from scratch, tests it, and leaves it for later runs. |

An install definition is `environments.yml`, this folder, `install_clis.py`, the `command` and `[install]` part of each
`clis/*/cli.toml`, and the Go version in `go.mod`. Each machine drives every agent CLI right after installing it, and
is stored only when that works. A failed nightly build therefore leaves the previous machines in use. They expire after
five days, and a run that finds none builds its own.

Only artifacts of a run on this repository's `main` branch are reused. A pull request cannot place one there, from a
branch or a fork, and its jobs hold a read-only token and no secrets. Release builds use none of this.

Go modules added since the last build are downloaded by the job that needs them.

## What is covered

| Platform | Test suite | Terminal and SSH scenarios | Agent CLIs |
| --- | --- | --- | --- |
| Linux x64 | `test-linux`, `tmux *` | `e2e`, `tmux *` | all 14 |
| Linux arm64 | `tests (linux arm64)` | same job | all 14 |
| macOS arm64 | `test-macos` | `real-clis (macos)` | all 14 |
| macOS x64 | `tests (macos x64)` | `real-clis (macos-intel)` | all 14 |
| Windows x64 | `test-windows` | `ssh-windows-client` | 13, Command Code does not support Windows |
| Windows arm64 | `tests (windows arm64)` | none | 13, as above |
| WSL 2 x64 | `wsl2 (tests)` | `wsl2 (scenarios)` | all 14 |

- **tmux:** 3.1c, 3.2a, 3.3a, 3.4, 3.5a, 3.7c and 3.8a from source, 3.6 of Ubuntu, and the current one of Homebrew.
- **psmux:** 3.4.0, on x64 and arm64.
- **Shells:** sh, bash, zsh, fish and dash on macOS and WSL 2, those of the runner on Linux, PowerShell 7 on Windows.
- **SSH clients:** OpenSSH on Linux, macOS and WSL 2, and the `ssh.exe` of Windows against a Linux host.

Not covered: signed-in CLIs and model answers, terminal programs such as Ghostty or Windows Terminal (the scenarios read
the frames through tmux), the terminal scenarios on native Windows (they need a POSIX terminal), and WSL 2 on arm64.
