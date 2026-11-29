# Security policy

Gaia holds its users' credentials, so we treat security reports as the
highest priority.

## Reporting a vulnerability

Report privately through GitHub's private vulnerability reporting: open the
repository's **Security** tab and choose **Report a vulnerability**. Do not
open a public issue, discussion or pull request for a suspected
vulnerability.

Include what you can: the affected version (`gaia --version`), the steps to
reproduce, and the impact you expect.

## What to expect

- An acknowledgement within 3 working days.
- An initial assessment within 10 working days.
- A fix released before the issue is discussed in public. We will agree a
  disclosure date with you and credit you in the advisory unless you ask us
  not to.

## Credentials

What Gaia does with your credentials, and what it cannot protect against.
Which credential goes to which client is in
[docs/providers.md](docs/providers.md).

### What the host holds

The host holds every credential: subscription tokens and logins, and
provider API keys. They are in its built-in encrypted store, in the host
database: each secret is sealed with an authenticated cipher under a
random data key, and the data key is wrapped by the store's key. No
command and no API call returns a secret. Only the host process reads
them, to hand a subscription to a session or to put an API key in a
request it forwards. Compromise of the host, or of the user account it
runs as, is compromise of every credential. It is the one machine to
harden.

### Key file or passphrase

- **Key file (the default).** The store's key is a file, mode 0600, in a
  0700 directory under your user's configuration directory and outside
  the state directory. The host opens the store from it by itself, so it
  works after a reboot with no one present. The cost: **anyone who can
  read the host user's files can read the key file, and so every stored
  credential.** A backup of the state directory alone opens nothing; a
  backup holding both does.
- **Passphrase (opt-in).** `gaia unlock --set-passphrase` seals the data
  key with a passphrase through a memory-hard key derivation, and removes
  the key file. The passphrase is never stored. The trade: after every
  host restart the store is locked until someone runs `gaia unlock` on the
  host machine. While it is locked no credential can be added, rotated,
  removed or lent, so profile sessions cannot start; sessions without a
  profile, `gaia nodes` and `gaia ls` keep working.

### What a node and a session can read

- **A node** holds no credential at rest. For a subscription session it
  receives the lent secret from the host, in memory, at session start, and
  passes it to the session: in the session's environment (Claude Code), or
  in a private 0700 directory removed after the session (opencode, which
  keeps its login in a store of its own). It never receives an API key.
  Any process running as the node's user can read a session's environment
  and that private directory while the session runs: the same trust as
  that user's shell.
- **A session** is untrusted. It can read its own environment, so an agent
  can read the subscription token it was lent, as the provider's client
  needs it to sign in. A session lent an API key gets a session token
  instead: it works only while the session lives, only from that session's
  node, only through Gaia's proxy, and only for the one credential the
  session was lent. The key never leaves the host.
- A profile session does not inherit the node user's provider variables or
  the client's own configuration directory, so it uses the lent credential
  and never a login already on that machine.

### File modes

State directories are 0700; the host database, the key file, scrollback
files and the node forwarder's port file are 0600; the local socket is
0600 in a 0700 directory. Credentials can be added from any enrolled
machine; a secret is read from a prompt without echo or from standard
input, never from an argument or an environment variable, so it is in no
process list or shell history.

### What redaction covers, and what it cannot

Every secret value Gaia handles is registered with a redactor before it is
used, on the host and on the node. Registered values are replaced with
`[REDACTED]` in the daemons' logs, in session scrollback (what `gaia logs`,
`gaia attach` and `gaia run --wait` show, and what is on disk), and in
error messages. For an opencode login, every string inside it is
registered. Tests plant a secret of each kind and search the logs,
scrollback, API answers, `-o json` output, process arguments, service
units and state directories for it.

Redaction matches exact values. It cannot catch:

- a secret the agent transforms before printing it (encoded, split across
  lines, quoted in pieces);
- a secret Gaia was never given: one the agent reads from elsewhere, or a
  new token the provider issues during the session;
- anything the agent writes to files, to the repository, or sends over
  the network, including to the provider;
- anything another process of the node's user reads from the session.

Treat scrollback as sensitive: it may hold code and other secrets the
agent printed.

### When a credential leaks

1. Revoke it with the provider first: rotate the API key in the
   provider's console, or sign the subscription out (for a `claude
   setup-token` token, revoke it in your Claude account; for a ChatGPT
   login, sign out of the sessions in your OpenAI account).
2. Put the new one in with `gaia creds rotate NAME` (standard input or
   the prompt). Every later session gets the new secret. A running
   API-key session uses the new key from its next request: the proxy reads
   the stored key on each one. Rotating a key does not revoke the
   session's own token, so that session keeps working; stop it with `gaia
   stop` if it must not. A running subscription session keeps the login
   it was lent until it ends; stop it with `gaia stop` if it must not.
3. Or remove it with `gaia creds remove NAME` (after taking it out of
   every profile's pool). A running API-key session's next request is
   refused at once.
4. If the host's key file or the host user's account leaked, treat every
   stored credential as leaked: revoke them all, then consider the
   passphrase option.
5. `gaia creds list --events` shows who added, rotated and removed what,
   and on which machine. `gaia usage` shows which sessions used which
   credential.

If you believe Gaia itself exposed a secret, report it as a vulnerability
(above).

## Supported versions

Gaia is pre-alpha. Only the latest commit on `main`, and once releases exist,
the latest release, receive security fixes.
