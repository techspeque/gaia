# Agent CLIs: what was observed

What Gaia assumes about each agent CLI, and what was seen when the
assumption was checked against the installed program. No real credential
is used in these checks.

## Claude Code: subscription token through the environment

Checked on 2026-11-28 with Claude Code 2.1.332 on macOS 27.0 (arm64), for
phase-2-ws-2.5. Run by hand outside the coder session, which was not
permitted to run `claude`.

Set-up, the same for every case unless the table says otherwise:

- the environment built from nothing (`PATH`, `HOME`, `TERM`, `USER`,
  `LOGNAME` and the variables below; no other `ANTHROPIC_*` or `CLAUDE_*`
  variable);
- `ANTHROPIC_BASE_URL` pointing at a test upstream on 127.0.0.1 that
  records, for each request, the method, the path, the authorization
  scheme and which known value the header carried, never the value, and
  answers 401;
- a fake token, and a different fake value planted as a local login in
  `$HOME/.claude/.credentials.json` (the `claudeAiOauth` object, expiry
  far in the future, mode 0600) under a throwaway `HOME`;
- `CLAUDE_CONFIG_DIR` naming a fresh, empty directory, mode 0700;
- `claude -p "say ok"`, standard input from `/dev/null`, in an empty
  working directory.

The machine also holds a real Claude Code login in the macOS login
keychain. The upstream would have reported a value that was neither fake
as "other"; it never did.

| Case | Token variable | `CLAUDE_CONFIG_DIR` | `HOME` | What reached the upstream | Output, exit |
|---|---|---|---|---|---|
| 1 | `CLAUDE_CODE_OAUTH_TOKEN` = fake | fresh | throwaway, planted login | `POST /v1/messages`, `Authorization: Bearer` fake token, twice; no `x-api-key` | the upstream's 401, exit 1, 2.6 s |
| 2 | none | fresh | throwaway, planted login | no model request | `Not logged in · Please run /login`, exit 1 |
| 3 | none | not set | throwaway, planted login | `POST /v1/messages`, `Bearer` planted login | the upstream's 401, exit 1 |
| 4 | none | fresh | the real one | no model request | `Not logged in · Please run /login`, exit 1 |
| 5 | `CLAUDE_CODE_OAUTH_TOKEN` = fake | fresh | the real one | `POST /v1/messages`, `Bearer` fake token, twice | the upstream's 401, exit 1 |
| 6 | `ANTHROPIC_AUTH_TOKEN` = fake | fresh | throwaway, planted login | `POST /v1/messages`, `Bearer` fake token, 8 times in 90 s | no output; still retrying when stopped at 90 s |

Every case also sent one `HEAD /api/hello` with no authorization header.
The model requests carried `anthropic-beta` values that include
`oauth-2025-04-20`. Neither fake value was in any request body.

What this confirms:

- **`CLAUDE_CODE_OAUTH_TOKEN` alone authenticates `claude -p`** on a
  machine with no login: the value arrives as the bearer header of the
  model request (case 1).
- **`CLAUDE_CONFIG_DIR` hides a login already on the machine**, on macOS
  too: with a fresh directory neither the planted file login (case 2)
  nor the real keychain login (case 4) is used, and no model request is
  made. Case 3 is the control: without the variable the planted login is
  used.
- **The lent token wins over a login on the machine** (cases 1 and 5).
- **A fresh directory raises no prompt in a headless session**: `claude
  -p` printed nothing but the result line and did not wait for input.
- **The token is not written to the configuration directory.** After
  each run the directory held four files (`.claude.json`, a plugin store
  file, a session transcript, a backup of `.claude.json`); none contained
  the fake token.
- `ANTHROPIC_BASE_URL` moves every model request to the given address.
  Case 6 is a first observation for the forwarder (workstream 2.8), which
  confirms its own assumptions: `ANTHROPIC_AUTH_TOKEN` also arrives as a
  bearer header, and against a 401 that client kept retrying.

What it does not confirm:

- **An interactive `claude`.** Started on a terminal with the case 1
  environment, it showed the first-run text-style chooser ("Let's get
  started. Choose the text style…") and made no model request in 15 s. A
  person attached to the session can answer it; whether the token then
  authenticates the interactive session was not observed.
- **How long a `claude setup-token` token lasts.** A fake token cannot
  show it.
- **Linux.** The check ran on macOS only.
- A successful answer: the upstream refuses every request, so only the
  request was observed.

The same check, case 1 with the planted login as the thing that must not
be sent, is kept as a test: `internal/node/claude_confirm_test.go` runs the
installed `claude` and fails unless every model request that reaches the
test upstream carries the fake token, and the configuration directory
holds no copy of it afterwards. It is skipped, saying why, when `claude`
is not on `PATH`. On 2026-11-28, with Claude Code 2.1.332 on macOS, it saw
two model requests, both with the fake token.

### What Gaia does with it

A session started with a profile whose pool lends a Claude Code
subscription (`gaia run --profile P -- claude …`) runs with:

- the node user's environment, without any credential variable
  (`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`,
  `OPENAI_API_KEY` and the others of `core.CredentialEnvVars`), any
  base-URL variable (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`) or
  `CLAUDE_CONFIG_DIR`, compared without case;
- then the profile's env template;
- then `CLAUDE_CONFIG_DIR` set to `<session dir>/client`, created empty at
  mode 0700 before the agent starts and removed when the session ends,
  including by a later daemon that finds it ended;
- then `CLAUDE_CODE_OAUTH_TOKEN` set to the lent token.

The token reaches the node only inside the host's start request, for an
`ARGV[0]` whose base name is `claude` (checked on the host and again on
the node), and is registered with the node's log redactor as the request
is decoded. It is in the agent's environment and the supervisor's memory,
never in a file Gaia writes, a log line, the stored scrollback (redacted),
an API response or an argument list. A session without a profile is
unchanged: it inherits the node user's environment as it is.
