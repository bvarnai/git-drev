# Spec: git-drev put

## 1. Command Signature
- **Usage:** `git-drev put [flags] [<source_directory>]`
- **Arguments:**
  - `[<source_directory>]` *(optional)*: Local directory to upload. Defaults to repository `workdir` (e.g. `data`).
- **Flags:**
  - `-s`, `--sequence <uint64>`: Explicit sequence number for concurrent ordering. Defaults to Unix timestamp seconds (`time.Now().Unix()`).
  - `--no-sequence-check`: Disable sequence comparison during stale-push resolution, forcing a rebase onto `origin/<branch>`.
  - `-f`, `--force`: Bypass local workdir base-revision and remote-ahead preflight checks.
  - `--stats`: Instruct `rsync` to print transfer statistics.
  - Standard global flags: `--help` (`-h`), `--version`, `--verbose` (`-v`), `--quiet` (`-q`), `--no-color`.

## 2. Prerequisites & Environment
- **Required host binaries:** `git` (>= 2.25.0), `ssh`, `rsync` (>= 3.1.0).
- **Environment variables read:** `GIT_DIR`, `GIT_WORK_TREE`, `GIT_PREFIX`, `GIT_DREV_CONFIG`, `GIT_DREV_HOOK_TIMEOUT` (default `5m`), `NO_COLOR`, `GIT_DREV_COLOR`.
- **Environment variables injected into hook:** `GIT_DREV_VERSION`, `GIT_DREV_UUID`, `GIT_DREV_SEQ`, `GIT_DREV_BRANCH`, `GIT_DREV_WORK_DIR`, `GIT_DREV_ROOT`.
- **Working directory requirements (GIT_PREFIX behavior):** Can be invoked from any repository subdirectory; operations are executed relative to repository root (`git rev-parse --show-toplevel`). Explicit `<source_directory>` is resolved relative to invocation `PWD`.
- **Git state assertions:**
  - Must be inside a valid, non-bare Git working tree (`git rev-parse --is-inside-work-tree` == `true`).
  - Valid configuration resolved across the 3-tier cascade (`~/.config/git-drev/config.yaml`, `$GIT_DREV_CONFIG`, `.git-drev.yaml`).
  - `HEAD` must be attached to an active branch (`git symbolic-ref --quiet --short HEAD`). Detached HEAD fails immediately with Exit Code `4`.
  - Git index must not be locked (`.git/index.lock` must not exist).

## 3. Core Execution Flow
1. **Context & Argument Verification:**
   - Verify argument count is 0 or 1.
   - Parse `--sequence` if provided as `uint64`. Defaults to current epoch seconds.
   - Resolve source directory and assert it exists on local filesystem (`os.Stat(sourceDir).IsDir()`).
   - Assert `HEAD` is attached to a branch and `.git/index.lock` is absent.
2. **Preflight Stale-Workdir & Remote-Drift Guards:**
   - **Local Workdir Base-Revision Check:** When uploading from the configured repository `workdir` (`<repo-root>/<workdir>`) without `--force` or `-s`/`--sequence`, inspect `HEAD` commit metadata. If `HEAD` carries a valid non-zero revision UUID (including non-zero branch creation markers), load `<git-dir>/drev/state.json` (where `<git-dir>` is resolved via `git rev-parse --git-dir`). If `state.json` does not exist, skip this guard (preserving backward compatibility for fresh CI clones and upgraded producer repositories). If `state.json` exists, fail with `errcode.ErrGitState` (Exit Code `4`) and an actionable hint before baseline clone or upload if `state.json` is corrupted/unreadable, records a different `workdir`, has `complete: false`, or records a UUID different from `HEAD`. Unborn `HEAD`, `ZeroUUID` markers, `-s`/`--sequence`, and explicit custom `<source_directory>` paths skip this check.
   - **Remote-Ahead Preflight Check:** When neither `--force` nor `-s`/`--sequence` is provided, query `origin/<branch>` via `git ls-remote --exit-code --heads origin refs/heads/<branch>`. If the remote branch exists and its commit SHA differs from local `HEAD`, fail with `errcode.ErrGitState` (Exit Code `4`) before baseline clone or upload. Unpublished remote branches (`ls-remote` exit code `2`) proceed cleanly; network or Git errors propagate as `ErrGitExec` (Exit Code `5`).
3. **UUID Generation:**
   - Generate cryptographically random RFC 4122 v4 UUID (`crypto/rand`).
   - Log `[git-drev] Directory revision uuid is '<uuid>'`.
4. **Remote Baseline Cloning (Copy-on-Write Optimization):**
   - Inspect parent revision UUID on `HEAD`.
   - If a valid non-zero parent UUID exists:
     - Display TTY spinner `Cloning baseline revision '<short-uuid>...' on host '<host>'` (where `<short-uuid>` is the 13-character two-segment UUID prefix, e.g. `1afec2ea-4b75`).
     - Execute remote hardlink clone via SSH: `cp -al -- <remote.path>/<parent_uuid> <remote.path>/<uuid>`.
     - If baseline clone succeeds, log debug details.
     - If baseline missing or purged: fallback to full copy and log `[git-drev] Unable to use previous revision, performing a full copy`.
   - If unborn branch or marker commit: skip baseline clone and log `[git-drev] Unable to use previous revision, performing a full copy`.
5. **Rsync Delta Upload:**
   - Log `[git-drev] Uploading directory revision '<short-uuid>...' to host '<host>'`.
   - Run `rsync -a --delete-during [flags] -e "ssh -T" <source_directory>/ <host>:<remote.path>/<uuid>/`.
   - Only new or modified files are transmitted over the wire.
   - On completion, log `[git-drev] Uploaded directory revision '<short-uuid>...' to host '<host>'`.
6. **Hook Execution (`.git-drev-put-hook`):**
   - If `.git-drev-put-hook` exists in repository root, execute with injected `GIT_DREV_*` environment variables and positional args.
   - If hook fails or times out, fail with Exit Code `1`.
7. **Commit Revision Metadata:**
   - Log `[git-drev] Staging revision metadata` in verbose mode and stage metadata: `git add --all` followed by `git reset -- <workdir>` (strictly ensuring local data `workdir` is not staged into Git).
   - Log `[git-drev] Committing revision metadata` in verbose mode and record metadata commit: `git commit --allow-empty -m '{"uuid":"<uuid>","seq":"<sequence>"}'`.
   - Resolve the new `HEAD` commit hash abbreviated to 7 characters (`git rev-parse --verify --quiet HEAD^{commit}`) and log `[git-drev] Committed revision metadata '<short-commit>'` (falling back to `[git-drev] Committed revision metadata` if unavailable).
8. **Publish with Optimistic Concurrency Control (OCC):**
   - Log `[git-drev] Pushing revision metadata to 'origin/<branch>'` in verbose mode and push commit to remote: `git push --force-with-lease origin refs/heads/<branch>`.
   - If push succeeds: if uploading from the configured `workdir`, atomically update `<git-dir>/drev/state.json` to `uuid: <uuid>`, `complete: true` (custom `<source_directory>` uploads leave `state.json` unchanged). Log `[git-drev] Pushed revision metadata to 'origin/<branch>'` and proceed to completion.
   - If push rejected due to stale reference (concurrent push):
     - Log `[git-drev] Stale info detected, trying to resolve`.
     - Fetch remote updates: `git fetch --all --prune`.
     - **Sequence Check:** If remote commit has strictly higher sequence (`remoteSeq > localSeq`) and `--no-sequence-check` is not set:
       - Log `[git-drev] Newer revision found, dropping older (hard reset)`.
       - Log `[git-drev] Hint: This is usually ok, you want to see the latest revision`.
       - Hard reset branch to upstream (`git reset --hard refs/remotes/origin/<branch> --`), leave `<git-dir>/drev/state.json` unchanged (since `workdir` still holds the local payload), and exit cleanly with Exit Code `0`.
     - **Rebase:** Otherwise, rebase local commit onto upstream: `git rebase --strategy-option=theirs refs/remotes/origin/<branch>`.
     - Retry `PushForceWithLease` (up to 5 attempts).
9. **Completion:**
   - Log elapsed time summary (`[git-drev] Took X min Y sec`) to `stderr` and exit cleanly with Exit Code `0`.

## 4. Error Handling & Exit Codes
| Exit Code | Error Category | Scenario | Emitted Stderr Pattern |
| :--- | :--- | :--- | :--- |
| `0` | `nil` | Revision uploaded and published, or older revision dropped gracefully. | None (operational logs on `stderr`). |
| `1` | `errcode.ErrRuntime` | `.git-drev-put-hook` failed or timed out. | `[git-drev] Error: Put hook '.git-drev-put-hook' failed: <details>` |
| `2` | `errcode.ErrUsage` | Invalid flag, extra arguments, non-existent source directory, or invalid `--sequence`. | `[git-drev] Error: <usage error>` |
| `2` | `errcode.ErrUsage` | Mutually exclusive flags passed (`--verbose` and `--quiet`). | `[git-drev] Error: flags --verbose and --quiet cannot be used together` |
| `3` | `errcode.ErrNotRepository` | Outside Git working tree or inside a bare repository. | `[git-drev] Error: Not inside a Git working tree` |
| `3` | `errcode.ErrConfig` | Missing, unreadable, or invalid `.git-drev.yaml` configuration. | `[git-drev] Error: Configuration error in '<path>': <detail>` |
| `4` | `errcode.ErrDetachedHead`| Repository is in detached HEAD state. | `[git-drev] Error: Detached HEAD state detected, aborting`<br>`[git-drev] Hint: Use "git-drev select <branch>" to select a branch first.` |
| `4` | `errcode.ErrGitState` | Git index is locked (`.git/index.lock` exists). | `[git-drev] Error: Git index is locked ('.git/index.lock' exists)` |
| `4` | `errcode.ErrGitState` | Existing `<git-dir>/drev/state.json` is incomplete, corrupted, records a different `workdir`, or is based on a different UUID than `HEAD` (without `-s` or `--force`). | `[git-drev] Error: Local workdir '<workdir>' ...`<br>`[git-drev] Hint: Run "git-drev get" to download HEAD first, or pass "--force" to upload anyway.` |
| `4` | `errcode.ErrGitState` | Remote branch `origin/<branch>` has moved ahead of local `HEAD` (without `-s` or `--force`). | `[git-drev] Error: Remote branch 'origin/<branch>' has moved ahead of local HEAD`<br>`[git-drev] Hint: Run "git-drev get --latest" to update to origin/<branch>, or pass "--force" to upload anyway.` |
| `5` | `errcode.ErrGitExec` | Git staging, commit, fetch, reset, or push exceeded max retries. | `[git-drev] Error: <operation> failed: <git stderr>` |
| `7` | `errcode.ErrTransport` | SSH connection failure or `rsync` upload failure. | `[git-drev] Error: Unable to put directory revision: <details>` |
| `130`| `errcode.ErrInterrupted` | Execution interrupted via `SIGINT` / `SIGTERM`. | `[git-drev] Error: Operation interrupted` |

## 5. Edge Cases & Behavioral Notes
- **Server-Side Baseline Hardlinking:** By cloning the parent UUID directory via `cp -al` on the remote server prior to running `rsync`, unchanged files across builds consume zero network transmission bandwidth and zero additional disk blocks.
- **Atomic Cleanup on Interruption:** If `put` fails or is interrupted during `rsync`, a deferred cleanup handler removes the in-flight remote directory (`<remote.path>/<uuid>`) via SSH to avoid leaving uncommitted orphan snapshots on the server.
- **Stale Push Resolution:** In CI/multi-builder pipelines where two builds complete simultaneously, sequence-based OCC avoids build races: the older build gracefully yields and adopts the newer build.
- **Windows & Colon-Bearing Local Paths:** Before invoking `rsync`, Windows drive-qualified source paths (`<drive>:/...`) are translated to `./<rel>/` relative to the current working directory when inside it, or executed with `rsync`'s working directory set to the source directory (`./`) otherwise; relative paths containing `:` before `/` are prefixed with `./` so POSIX `rsync` ports do not treat the prefix as a remote host.
