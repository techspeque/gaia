---
type: adr
id: 0003
title: Subscriptions are injected into official clients; API keys are proxied
status: accepted
date: 2026-11-20
phase: 2
---

# ADR-0003: Subscriptions are injected into official clients; API keys are proxied

> Phase: 2 | Status: accepted | Date: 2026-11-20
> Decision drivers: let each user manage their subscriptions and keys from one place, across many machines, within provider terms.

## Context

Two kinds of credential exist:

- **Subscriptions** (Claude Pro/Max, ChatGPT plans). The owner may use them on
  any number of their own machines through the provider's official client.
  Anthropic limits subscription credentials to Claude Code and claude.ai;
  other tools and relays are not permitted. `claude setup-token` issues a
  long-lived token for headless use, read from `CLAUDE_CODE_OAUTH_TOKEN`.
- **API keys** (Anthropic API, OpenAI API, Azure AI Foundry). Usable by any
  client, safe to proxy.

Provider terms move. Re-check before each release.

## Decision

Gaia distributes subscription credentials and proxies API keys, and never
mixes the two.

### Rules this decision implies:

1. A subscription credential is bound to the client it was issued to: the provider's own CLI (`claude` for Anthropic), or another client the provider lets sign in with that subscription (`opencode` for a ChatGPT login made with opencode). Gaia injects it only when the session's argv[0] is that client. (Amended 2026-11-28. Anthropic allows its subscriptions only in its own client, so a Claude subscription is never given to another client.) When Metis launches through `gaia run` (ADR-0009), Gaia starts the client itself, so the check applies directly. A session running `metis auto` on a node gets no subscription credentials; its agent sessions should go through `gaia run` instead.
2. Subscription credentials reach the node in memory at session start and enter only that session. Where the client reads a credential from its environment, it is never written to node disk. Where the client reads only its own store, the node imports it with the client's own command into a per-session directory, mode 0700, on memory-backed storage where the OS has one, and deletes the directory when the session has ended and the host holds the result. (Amended 2026-11-28.)
3. Gaia never sits in the request path of subscription traffic. No proxy, relay or replay.
4. API keys never leave the host process once stored. Sessions get a base URL on the node forwarder and a session token. A key being added from another enrolled machine passes through that machine's daemon in memory on its way to the host, and is never stored or logged there (amended 2026-11-28).
5. Session tokens are scoped to one session and the credential it was lent from its profile's pool, and expire when the session ends.
6. Credential secrets never appear in logs, scrollback, the UI or API responses.
7. A subscription credential belongs to one user. In a multi-user installation, Gaia injects it only into sessions that user starts; it is never shared across users. API keys may be shared by profile, as the provider allows.
8. The client refreshes a subscription login, never Gaia. When a session ends, the node returns the client's stored login to the host, which keeps it if it changed. A login its client refreshes is lent to one session at a time; a token that is not refreshed may serve several sessions at once. (Added 2026-11-28.)

## Consequences

### Positive
- One place to add, rotate and revoke every credential for every machine.
- Subscription use stays inside the official client.
- API-key usage is metered per session for free.

### Negative
- A session can read its own injected subscription token. Accepted; mitigated by per-session scope, rotation and revocation.
- Subscription usage is not visible on the wire; Gaia estimates it from session runtime and client output.
- Host outage stops API-key sessions mid-flight.

### Neutral
- All machines share one subscription's limits; Gaia must account for that (OVERVIEW §8).

## Alternatives Considered

| Option | Pros | Cons | Why rejected |
|---|---|---|---|
| Proxy subscription traffic, inject token at the proxy | Token never on the node | Relays a consumer credential through a third-party component | Terms risk; account risk |
| Copy `~/.claude` credentials to each node | Simple | Secrets at rest everywhere, no central rotation | Defeats the purpose |
| API keys on nodes via env | No proxy | Keys at rest in session env, no metering | Proxy is cheap |

## References

- ADR-0005, ADR-0007
