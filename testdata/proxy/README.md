# Proxy WebSocket fixtures

The messages of one OpenAI Responses API exchange over a WebSocket
(`GET /v1/responses` upgraded, as opencode sends it), one JSON message per
line. The content, ids and model names are invented; no key, token, host
name or address is in them. The structure follows the provider's
documented WebSocket mode and streaming events (`docs/providers.md`).

`internal/proxy/wsusage_test.go` makes frames of these messages as a
server and a client would send them (plain, permessage-deflate with and
without context takeover, fragmented, with control frames between),
passes them through the proxy both ways, and checks that each side
receives the other's bytes unchanged and that the usage of each completed
response is recorded.

| File | Direction | What |
|---|---|---|
| `openai-responses-ws-client.jsonl` | client → server | two `response.create` messages |
| `openai-responses-ws-server.jsonl` | server → client | the events of two responses on the one connection |

| Response | Model | Tokens in | Tokens out |
|---|---|---|---|
| first | `gpt-test-model-ws-1` | 1204 | 31 |
| second | `gpt-test-model-ws-1` | 1490 | 17 |
