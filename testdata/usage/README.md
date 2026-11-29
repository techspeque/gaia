# Usage fixtures

Upstream response bodies, one per usage shape the proxy reads
(`core.UsageAnthropic`, `core.UsageOpenAI`), plain and streamed. The
content, ids and model names are invented; the structure follows each
provider's documented response format. `internal/proxy/usage_test.go`
sends each through the proxy and checks the recorded counts against the
table below and the client's bytes against the file.

| File | Content-Type | Model | Tokens in | Tokens out |
|---|---|---|---|---|
| `anthropic-message.json` | `application/json` | `claude-test-model-1` | 1545 (1200 + 300 cache write + 45 cache read) | 87 |
| `anthropic-stream.sse` | `text/event-stream` | `claude-test-model-2` | 1536 (512 + 1024 cache read) | 42 |
| `openai-chat.json` | `application/json` | `gpt-test-model-1` | 733 | 58 |
| `openai-chat-stream.sse` | `text/event-stream` | `gpt-test-model-2` | 219 | 17 |
| `openai-responses.json` | `application/json` | `gpt-test-model-3` | 3021 | 311 |
| `openai-responses-stream.sse` | `text/event-stream` | `gpt-test-model-4` | 88 | 9 |
