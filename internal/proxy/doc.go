// Package proxy is the pass-through reverse proxy and its session tokens
// (ADR-0005). A route is a provider row; a request on it carries a session
// token, which an Authorizer (the host) exchanges for the API key of the
// token's credential. The token is removed, the key set in the row's
// header, and the request and its answer forwarded unchanged.
//
// With a UsageRecorder, each upstream response's model and token counts
// are read from a bounded copy of its bytes as they pass, and one usage
// event is recorded per response (usage.go).
//
// It is the one leaf allowed to import creds.
package proxy
