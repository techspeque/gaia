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

## Usage over OpenAI's Responses WebSocket

opencode (2.3.2 and 2.4.3 seen) sends its main request to the OpenAI
Responses API over a WebSocket: `GET <base>/responses` with `Upgrade:
websocket`, `Sec-WebSocket-Extensions: permessage-deflate;
client_max_window_bits` and an `openai-beta: responses_websockets=…`
header. Beside it, it sends a short `POST <base>/responses` with
`stream: true` on a smaller model (the session title).

What OpenAI documents, read on 2026-12-01:

- WebSocket mode on the Responses endpoint: a turn starts with a
  `response.create` message whose payload is the normal create body
  without the transport-only fields; the client reads events until
  `response.completed`, and also handles `response.failed`,
  `response.incomplete` and `error`. The events are those of the
  streaming POST. One connection carries several responses, one at a
  time; a connection lasts at most 60 minutes.
  [WebSocket mode](https://developers.openai.com/api/docs/guides/websocket-mode),
  [WebSocket events](https://developers.openai.com/api/reference/resources/beta/subresources/responses/websocket-events),
  [Streaming events](https://developers.openai.com/api/reference/resources/responses/streaming-events).
- Not stated outright in what was read: that `response.completed` over the
  WebSocket carries `response.usage`. It is the same event as on the
  streaming POST, where it does; Gaia reads the same field, and a response
  whose usage cannot be read is recorded with its model and unknown
  counts.

What Gaia records (fix-0012): the proxy reads a copy of the WebSocket's
server-to-client messages, inflating them when permessage-deflate was
negotiated, and records one usage event per response: its tokens at
`response.completed`; its model and unknown counts when it ends with
`response.failed`, `response.incomplete` or `error`, or the connection
closes first. A connection that carried no readable response is one event
with unknown counts. Nothing on the wire changes in either direction.

The title POST: with a local upstream, opencode 2.3.2 reads the stream to
`response.completed` and then closes it. When the stream's end follows that
event at once, Gaia reads the tokens. When it comes later (seen with the
upstream holding the stream 50 ms after the event), opencode has already
closed the connection, so Gaia never sees the stream end, and the row has
the model (from `response.created`) and unknown counts. The gate's
`gpt-6-luna` row with unknown counts fits this; Gaia counts a stream's
tokens only when it was read to its end.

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
