# Providers: which credential goes to which client

Gaia stores credentials and hands each to a client as described below. It
does not tell you what a provider's terms allow. Whether a use of your
subscription or key is permitted is between you and the provider, under
the terms you accepted with them. Read them; the links are below
(ADR-0012 rule 8).

## What Gaia does with each kind

| Credential | How you get it | `gaia creds add` | Goes to | How |
|---|---|---|---|---|
| Claude subscription token | `claude setup-token`, on any machine with a browser | `--kind subscription --provider anthropic` | `claude` only | In `CLAUDE_CODE_OAUTH_TOKEN` of that one session's environment, with a private, empty `CLAUDE_CONFIG_DIR` |
| ChatGPT login through opencode | `opencode auth login`, then `opencode auth export` | `--kind subscription --provider openai` | `opencode` only | Imported with `opencode auth import` into a private directory for that one session; exported again after it and returned to the host |
| Anthropic API key | The provider's console | `--kind api_key --provider anthropic` | No client | Stays on the host. The session gets a base URL on its node's 127.0.0.1 forwarder and a session token; the host proxy puts the key in the request it forwards |
| OpenAI API key, and OpenAI-compatible vendors (OpenRouter, Groq, Mistral) | The provider's console | `--kind api_key --provider openai` (or `openrouter`, `groq`, `mistral`) | No client | As for the Anthropic key |

- A subscription is bound to the client it was issued to (ADR-0003 rule
  1). Gaia gives a Claude token only to a session whose `ARGV[0]` is
  `claude`, and an opencode login only to `opencode`. It never proxies,
  replays or relays subscription traffic: the client talks to the provider
  directly, as it would on your own machine.
- Gaia never performs a sign-in. You sign in with the provider's own tool
  and give the result to `gaia creds add` on standard input.
- A login the client refreshes (opencode's) is lent to one session at a
  time. A `setup-token` token and an API key may serve several sessions at
  once.
- API-key requests are forwarded unchanged apart from the key header. Gaia
  reads model and token counts from responses for `gaia usage`.
- What each client was observed to accept is in [agents.md](agents.md).

## The providers' terms

Anthropic (Claude, Claude Code, the Anthropic API):

- [Claude Code: legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)
- [Consumer Terms of Service](https://www.anthropic.com/legal/consumer-terms) (Claude Pro and Max subscriptions)
- [Commercial Terms of Service](https://www.anthropic.com/legal/commercial-terms) (API keys, Team and Enterprise)
- [Usage Policy](https://www.anthropic.com/legal/aup)

OpenAI (ChatGPT, the OpenAI API):

- [Terms of Use](https://openai.com/policies/terms-of-use) (ChatGPT subscriptions)
- [Services Agreement](https://openai.com/policies/services-agreement) (API keys, business plans)
- [Usage Policies](https://openai.com/policies/usage-policies)

OpenAI-compatible vendors:

- [OpenRouter terms](https://openrouter.ai/terms)
- [Groq terms of use](https://groq.com/terms-of-use)
- [Mistral AI terms](https://mistral.ai/terms)

opencode is a client, not a provider: a ChatGPT login used through it is
under OpenAI's terms.
