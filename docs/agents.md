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

## opencode: a login in a private directory

Checked on 2026-11-28 with opencode 2.3.2 on macOS 27.0 (arm64), for
phase-2-ws-2.6. Run by hand outside the coder session, which was not
permitted to run `opencode`. The machine has a real opencode login and a
running background service (`opencode serve --service`); neither was
read, used or changed.

Set-up: the environment built from nothing (`PATH`, `HOME`, `TERM`,
`USER`, `LOGNAME`, `OPENCODE_DISABLE_AUTOUPDATE=1`); a throwaway `HOME`; a
fake API-key login for OpenAI planted in it with `opencode auth login
openai --method key` (the "planted" login); a second fake key as the lent
login. "Private" below means `XDG_DATA_HOME`, `XDG_CONFIG_HOME`,
`XDG_STATE_HOME` and `XDG_CACHE_HOME` each naming a fresh directory, with
`HOME` still the throwaway one that holds the planted login. Model
requests were sent to a test upstream on 127.0.0.1 that records which
known value arrived, never the value, and answers 401.

| Step | Command (all with `--standalone` unless said) | Environment | Observed |
|---|---|---|---|
| 1 | `auth list --format json` | throwaway `HOME`, before planting | `[]`: the machine's real login is not seen |
| 2 | `auth export` | throwaway `HOME` | exit 0; a JSON array, one object per credential: `id`, `integrationID`, `label`, `active`, `value` (`{"type":"key","key":…}`), holding the planted key |
| 3 | `auth list --format json` | private | `[]`: the planted login under `HOME` is not seen |
| 4 | `auth import`, the step 2 JSON with the key replaced by the lent one, on standard input | private | `Imported 1 credential`, exit 0 |
| 5 | `auth export` | private | the lent key, the same credential `id`; not the planted one |
| 6 | `run -m openai/gpt-5.2 "say ok"`, standard input from `/dev/null` | private | `POST /v1/responses` (3) and `GET /v1/responses` (1), `Authorization: Bearer` lent key; no prompt; the upstream's error printed |
| 7 | the same | throwaway `HOME` only | the same requests with `Bearer` planted key (the control) |
| 8 | `auth list --format json` **without** `--standalone` | private | exit 1: `Managed service port 49374 on 127.0.0.1 is already in use by PID … (opencode serve --service)`. The client tried to start its own managed service on the default port, which the machine's own service holds |

What this confirms:

- **`XDG_DATA_HOME` moves the stored login.** With the four `XDG_*`
  variables set, everything opencode wrote was under them:
  `$XDG_DATA_HOME/opencode/opencode.db` (with `-shm` and `-wal`) and
  `$XDG_DATA_HOME/opencode/log/opencode.log`, plus empty `opencode`
  directories under the config, state and cache homes. Nothing was written
  under `HOME`, and the planted store there was not changed by the import.
  `OPENCODE_CONFIG_DIR` was not needed and not tried.
- **The login is in a SQLite database, not `auth.json`.** This version
  wrote no `auth.json`. Neither fake key is found as plain text in the
  database files.
- **`auth import` reads standard input and `auth export` prints the login
  back**, as the plan assumed, and what export printed is accepted by
  import unchanged.
- **`opencode run` uses the imported login, not one already on the
  machine** (steps 6 and 7), and raises no prompt in a headless run.
- **`--standalone` is needed**, on every command (`auth import`, `auth
  export`, `run`): without it the client starts or joins a per-user
  managed service on a fixed port, which fails on a machine where the
  user's own service runs (step 8). `--server` and `opencode service set
  port` were not tried.
- **File modes.** opencode creates its directories 0755 and the database
  files 0600. The 0700 on the private directory must be Gaia's.
- **opencode logs its argument list.** Each start writes a `cli starting`
  line with `args=[…]` to `opencode.log` in the data directory; a key
  given as an argument (tried with `--answer`) is in that log in clear.
  The lent login must reach opencode on standard input only. After steps
  4 to 6 the lent key was in no file under the private directories as
  plain text.

What it does not confirm:

- **A ChatGPT subscription login**: that an imported one works, and that
  opencode refreshes it in place in the private directory. Only an
  API-key login was used; a ChatGPT login cannot be faked. This waits for
  a real subscription at the gate.
- **`OPENAI_BASE_URL`** did not move opencode's requests: with it set, the
  request went to the provider's real address (carrying only a fake key).
  The provider's `options.baseURL` in `OPENCODE_CONFIG_CONTENT` did. This
  matters to the forwarder (workstream 2.8), which confirms its own
  assumptions.
- **Linux.** The check ran on macOS only.

The same check is kept as a test: `internal/node/opencode_confirm_test.go`
runs the installed `opencode` through Gaia's own directory form (the
`opencode` row of `core.Injections`): a throwaway `HOME` with a planted
API-key login, the four `XDG_*` variables pointed into a fresh 0700
directory, every command with `--standalone`. It fails unless the private
directory sees no login before the import, takes the lent one on standard
input, exports it back without the planted one, and `opencode run` sends
only the lent key to a local upstream (the planted one, with `HOME` alone,
as the control); unless nothing is written under `HOME` by those runs;
and unless the database files are 0600. It is skipped, saying why, when
`opencode` is not on `PATH`. On 2026-11-29, with opencode 2.3.2 on macOS,
it saw four model requests with the lent key in the private run and four
with the planted key in the control; and, unlike the hand check above, it
found the lent key as plain text in `opencode.db` after the run. Gaia does
not rely on the store encoding it: the login is in the client's own files,
in the 0700 private directory, for the session's lifetime only. It
cannot observe a ChatGPT login being refreshed: a fake login has nothing
to refresh, so that waits for a real subscription at the gate.

### What Gaia does with it

A session started with a profile whose pool lends an opencode
subscription (`gaia run --profile P -- opencode …`):

- **Before the session** the node makes a private directory for it, mode
  0700: on Linux under `$XDG_RUNTIME_DIR/gaia/<node>/sessions/<id>` when
  that is a directory (memory-backed), anywhere else
  `<session dir>/login`. In it are `data`, `config`, `state` and `cache`,
  each 0700, which `XDG_DATA_HOME`, `XDG_CONFIG_HOME`, `XDG_STATE_HOME` and
  `XDG_CACHE_HOME` point at. The node runs `opencode auth import
  --standalone` there, in the session's environment, with the lent login
  on standard input; a failed import fails the start (exit 92) and removes
  the directory.
- **The session** runs with the node user's environment without any
  credential, base-URL or `XDG_*` base-directory variable, then the
  profile's env template, then the four `XDG_*` variables. No variable
  holds the login. `--standalone` is added to every start: after a `run`
  subcommand, otherwise after `opencode` itself, so an interactive session
  (no subcommand) gets it too. The interactive start was not tried against
  the real opencode: the confirmation above ran `auth list`, `auth
  import`, `auth export` and `run` only.
- **After the session**, also when a later daemon finds it ended, the node
  runs `opencode auth export --standalone` in the directory and returns
  what it printed to the host (`POST /api/v1/sessions/{id}/login`, tailnet
  only; in-process in local-only mode). The host accepts it only from the
  session's own node and only while the session holds a live loan of a
  login its client refreshes; it stores the login when it differs (the
  store keeps the previous one), records a `rotate` event naming the node,
  and only then ends the loan. The node then removes the directory. A
  failed export returns no login: the host keeps the one it lent and ends
  the loan. A return the host cannot take is retried with backoff and the
  directory kept.
- **The order is what holds the loan.** The host ends a loan in the same
  write as it records a session's end, so the node reports the end, and
  answers a stop, only after the host has acknowledged the login. Until
  then the login stays lent and the next session waits for it.

The host stores what the export printed as it is, never reading it for
meaning. To redact it, host and node register the whole value and every
string value inside it of at least 8 bytes (`core.SecretStrings`); keys
and shorter words such as `oauth` are left, so they are not cut out of
every log line. The login is in the client's own files in the private
directory for the session's lifetime (OVERVIEW §3.3), never in an argument
list, a log line, the stored scrollback, an API response or a file Gaia
writes.

## API keys through the forwarder: where each client sends its requests

Checked on 2026-11-29 with Claude Code 2.1.332 and opencode 2.3.2 on macOS
27.0 (arm64), for phase-2-ws-2.8. Run by hand outside the coder session,
which was not permitted to run either CLI. The set-up is that of the two
sections above: the environment built from nothing, a throwaway `HOME`
holding a planted login for each client, a fake value as the token, and a
test upstream on 127.0.0.1 that records which known value arrived in which
header, never the value, and answers 401.

| Client | Command and environment | What reached the upstream | Output |
|---|---|---|---|
| Claude Code | `claude -p "say ok"`, standard input from `/dev/null`; fresh `CLAUDE_CONFIG_DIR` (0700); `ANTHROPIC_BASE_URL=http://127.0.0.1:P/anthropic`; the token in `ANTHROPIC_AUTH_TOKEN` | `POST /anthropic/v1/messages`, 7 times in 45 s, each `Authorization: Bearer` the token, no `x-api-key`; one `HEAD /anthropic/api/hello` with no authorization header | none; still retrying against the 401 when stopped at 45 s |
| opencode | `opencode run --standalone -m openai/gpt-5.2 "say ok"`, standard input from `/dev/null`; the four `XDG_*` variables naming fresh directories with no login (`auth list` there: `[]`); `OPENCODE_CONFIG_CONTENT={"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:P/openai/v1"}}}}`; the token in `OPENAI_API_KEY` | `POST /openai/v1/responses` (3) and `GET /openai/v1/responses` (1), each `Authorization: Bearer` the token, no `x-api-key` | the upstream's error, then exit |

What this confirms:

- **A base URL with a path is kept.** Claude Code sends to
  `<base>/v1/messages`, opencode to `<base>/responses` under the configured
  `baseURL`; neither drops the path prefix.
- **The token arrives as a bearer header** from both clients, and the
  planted login under `HOME` is never sent (Claude Code: the planted file
  login; opencode: the planted API-key login, still listed under `HOME`
  when checked just before the run).
- **The token is written to no file**: none of the 7 files in Claude
  Code's configuration directory and no file under opencode's private
  directories contains it. opencode's log there has its `args=[…]` lines
  and no mention of `OPENAI_API_KEY`.
- **opencode needs no stored login** when the key is in `OPENAI_API_KEY`.
- Neither run raised a prompt.

For the forwarder to know:

- Claude Code makes one unauthenticated `HEAD <base>/api/hello` before its
  model requests.
- Against a 401, Claude Code with `ANTHROPIC_AUTH_TOKEN` retries for at
  least 45 s without output; opencode gives up after 3 attempts.
- opencode also sends a `GET <base>/responses`: a WebSocket upgrade, over
  which it sends its main request as a `response.create` message; the
  `POST`s are its short title request (fix-0012; seen again with opencode
  2.3.2 on macOS against a local upstream that answered both). Gaia reads
  the usage of both: see [providers.md](providers.md), "Usage over
  OpenAI's Responses WebSocket".

What it does not confirm: a successful, streamed answer through either
client (the upstream refuses every request); usage figures in a real
response; Linux.

How Gaia uses it (the API-key rows of `core.Injections`): a Claude Code
session lent an Anthropic key gets `ANTHROPIC_BASE_URL` set to its node
forwarder's `/anthropic` route, the session token in
`ANTHROPIC_AUTH_TOKEN` and a private, empty `CLAUDE_CONFIG_DIR`; an
opencode session lent an OpenAI key gets the forwarder's `/openai` route
plus `/v1` as the `baseURL` in `OPENCODE_CONFIG_CONTENT`, the token in
`OPENAI_API_KEY`, its four `XDG_*` directories private and empty, and
`--standalone`. Any other client and provider pair takes no key: such a
start is refused (exit 92). The checks above are kept as
`internal/node/apikey_confirm_test.go`, skipped when a client is not on
`PATH`.

## Observed on Linux, with real credentials

Observed on 2026-11-30 at the Phase 2 gate, with Claude Code 2.1.332 and
opencode 2.4.3 on two Ubuntu 26.04 (amd64) machines, each running Gaia
0.0.4-rc.2 as a systemd user service. Credentials were real (a Claude
subscription token, a ChatGPT login exported from opencode, an Anthropic
and an OpenAI API key), except where a planted fake is named. Neither
client was signed in on either machine.

| Case | What ran | Observed |
|---|---|---|
| Claude subscription | `claude -p … --model haiku` (and `sonnet`, as a Metis coder) with a profile lending the token | the prompt completed; a Metis coder session wrote, verified and committed a slice |
| No profile | `claude -p …` | `Not logged in · Please run /login`, exit 1 |
| Planted local login | a fake `claudeAiOauth` login in `~/.claude/.credentials.json`, then `claude -p …` with the profile, then without | with the profile the prompt completed (the lent token won); without it `Failed to authenticate: OAuth session expired and could not be refreshed`, exit 1. The fake was removed |
| Anthropic API key | `claude -p … --model haiku` with an API-key profile | the prompt completed. The client's environment held `ANTHROPIC_AUTH_TOKEN` (a Gaia session token, not the key), `ANTHROPIC_BASE_URL` (the node's 127.0.0.1 forwarder) and `CLAUDE_CONFIG_DIR`; no key-shaped string in its environment or arguments. Through the proxy: one `HEAD /api/hello`, refused 401 by the proxy, then `POST /v1/messages`, 200; `gaia usage` counted the tokens |
| ChatGPT login | `opencode run -m openai/gpt-5.6-luna …` with the profile (and as a Metis reviewer) | the prompt completed; a second session on the same login waited ("no credential of profile chatgpt's pool (chatgpt-sub) is free; waiting up to 10m0s for one") and started when the first ended, with no new sign-in |
| No profile | `opencode run -m openai/gpt-5.4-mini …` | `Error: Model unavailable: openai/gpt-5.4-mini`, exit 1 |
| OpenAI API key | `opencode run -m openai/gpt-5.4-mini …` with an API-key profile | the prompt completed. The client's environment held `OPENAI_API_KEY` (a Gaia session token), `OPENCODE_CONFIG_CONTENT` and `XDG_DATA_HOME`; a child opencode process also had `OPENCODE_PASSWORD`, set by opencode itself. The host logged the model request as `GET /proxy/openai/v1/responses`; `gaia usage` showed these requests with no token counts (`unknown_requests`) |

Where the lent ChatGPT login lived: the service units on these machines
were installed from shells without `XDG_RUNTIME_DIR`, so the unit unsets
it and the node made each session's private login directory under
`<session dir>/login` in the state directory, on disk, not under
`/run/user/<uid>`. It was removed when each session ended.

Not observed: a ChatGPT login being refreshed in place during a long
session; an interactive `claude` or `opencode` under a profile.
