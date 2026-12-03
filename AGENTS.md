# AGENTS.md — working with the Freebox API in this repo

This Terraform provider wraps the Freebox OS HTTP/WebSocket API via the
[`free-go`](https://github.com/NikolaLohinski/free-go) client library. If
you're an AI coding agent (or a human) adding or changing resource/data
source schema here — especially fields that mirror an underlying Freebox
API field — read this first.

## The public docs at dev.freebox.fr are outdated — don't rely on them alone

https://dev.freebox.fr is the obvious, official-looking place to look up the
Freebox API. But it lags behind what's actually shipped on real firmware:
fields and endpoints that exist and work on current Freebox OS can be
entirely missing from it.

Concrete example: the VPN Server API page documents the OpenVPN-specific
settings but says nothing about WireGuard (`conf_wireguard`, `VPNUserType`),
even though that whole page is marked `[UNSTABLE]` — yet WireGuard VPN
servers/users are a real, queryable feature on current firmware (see
[free-go#59](https://github.com/NikolaLohinski/free-go/pull/59) and its
discussion). Absence from the public docs is not evidence a feature doesn't
exist, and a reviewer in that PR initially (and understandably) assumed the
new fields were reverse-engineered for exactly this reason.

**The authoritative, up-to-date reference is the Freebox itself.** Every
Freebox serves its own current API documentation locally — reachable from
your LAN, or through the Freebox OS web UI — which stays in sync with
whatever that box's firmware actually implements, unlike the public site.

When a schema attribute you're adding or changing here corresponds to a
Freebox API field whose name, type, or shape doesn't match (or isn't in) the
public docs:

1. Confirm it against a real Freebox directly (e.g. via `curl` against its
   local API, or by inspecting requests/responses through the Freebox OS
   web UI) instead of assuming the public docs are complete.
2. If the underlying client support doesn't exist yet in `free-go`, that's
   where it needs to land first — check there for the same guidance (see
   its own `AGENTS.md`) before adding schema here that has nothing to call
   into.
3. Note which Freebox OS/firmware version you confirmed it against — `GET
   /api_version` on the box returns this — in the PR description at least,
   and ideally as a short code comment near the new attribute.
4. Where practical, verify against a real Freebox rather than only against
   the Ginkgo acceptance suite's assumptions, since that suite itself only
   proves internal consistency, not that the modeled API shape matches a
   real box.

## Build and test commands

- `go build ./...` and `go vet ./...` are safe and fast.
- Do NOT run a bare `go test ./...` or `go test ./internal/...`. All of
  this repo's tests live in a single Go package (`internal`), so either
  invocation also runs `TestProvider` in `internal/suite_test.go`, which
  registers a Ginkgo acceptance suite requiring a live, credentialed
  Freebox (`FREEBOX_TOKEN` env var, plus `FREEBOX_ENDPOINT`/`FREEBOX_VERSION`/
  `FREEBOX_APP_ID`) and does real network calls, some with `Eventually`
  waits of 1-5 minutes. Without a reachable, credentialed Freebox this
  fails slowly or hangs rather than failing fast.
- Scope test runs to skip it, e.g.:
  ```
  go test ./internal/... -run 'TestYourFunctionName|TestAnotherOne'
  ```
  Any `-run` pattern that doesn't match `TestProvider` avoids executing
  Ginkgo's `BeforeSuite` entirely.

## Supported API version isn't stated anywhere visible

Today there's no visible, explicit statement of which Freebox API version
range this provider targets or has been verified against. If you're
touching version-sensitive behavior, state the Freebox OS/API version you
verified against in your PR, and consider whether the supported version
range belongs somewhere more visible (README? here?) — left open rather
than asserting a specific number on the project's behalf.
