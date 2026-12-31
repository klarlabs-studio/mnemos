# Release update check

`mnemos version` (`mnemos --version`) and `mnemos doctor` can tell you when a
newer stable release is out — for example `1.5.0 is out, you have 1.4.2` — and
note when any release in between includes a security fix.

Mnemos only tells. It never downloads or installs anything, and needs no
external tool (`gh`, `curl`, etc.) to check.

## What is asked

Mnemos sends one unauthenticated `GET` request to the public GitHub releases
API:

```text
GET https://api.github.com/repos/klarlabs-studio/mnemos/releases?per_page=100
User-Agent: mnemos
Accept: application/vnd.github+json
```

Nothing about the user, the machine, the operating system, the installed
version, or the project is sent. No token or cookie is attached.

The response is treated as untrusted: only strictly validated Semantic
Versioning 2.0.0 release numbers are stored or displayed, and drafts and
prereleases are ignored when selecting the latest release. Mnemos looks at the
100 newest releases, so the note about a security fix covers those.

## When it asks

- **Only in `mnemos version` (`--version`) and `mnemos doctor`.** Never during
  queries, ingest, hooks, `mnemos serve`, `mnemos mcp`, or library calls.
- **At most once a day.** The answer is cached locally at
  `$XDG_DATA_HOME/mnemos/cache/update-check.json` (default
  `~/.local/share/mnemos/cache/update-check.json`) for 24 hours.
- **Never in CI.** Standard CI variables (`CI`, `CONTINUOUS_INTEGRATION`,
  `GITHUB_ACTIONS`, `GITLAB_CI`, `CIRCLECI`, `TRAVIS`, `BUILDKITE`,
  `JENKINS_URL`, `TF_BUILD`, `TEAMCITY_VERSION`, `BITBUCKET_BUILD_NUMBER`)
  suppress the check.
- **Never without a terminal.** Piped, redirected, or non-interactive runs do
  not query the network.
- **Never on development builds.** `dev`, commit hashes, `-dirty` builds, and
  `git describe` snapshots are not compared. Prereleases (such as `1.5.0-rc.1`)
  are compared using SemVer 2.0.0 precedence.
- **Silent on failure.** Without a network, or when the response is slow or
  unreadable, nothing is printed and the command works as before.

## Output

- **Human output:** when a newer release exists, one line is written to
  `stderr` so `stdout` stays unchanged for scripts. When up to date or not
  checked, nothing extra is written.
- **JSON output (`--json`):** both `mnemos version --json` and
  `mnemos doctor --json` include an `"update"` object with `"status"` set to:
  - `"update_available"` — a check succeeded and a newer stable release exists
    (includes `"current"`, `"latest"`, `"checked_at"`, and `"security_fix": true`
    when an intervening release contains a security fix);
  - `"up_to_date"` — a check succeeded and no newer release exists;
  - `"not_checked"` — the check was skipped or could not complete. `"up_to_date"`
    is never reported unless a check actually succeeded.

## How to switch it off

Use either the environment variable or the `mnemos.yaml` setting (the
environment variable overrides the file):

```sh
export MNEMOS_UPDATE_CHECK=off   # also accepts: false, 0, no
```

```yaml
# .mnemos/mnemos.yaml or ~/.config/mnemos/config.yaml
update_check: off
```
