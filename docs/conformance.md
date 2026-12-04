# Go-target conformance

This document records the Go implementation's current behavior and boundaries. It does not claim complete behavioral or language parity. The Go target uses ordinary Go code and Go-native dependencies; no Lua/foreign-language block is executed or supported.

## Available in ll-go

- **Shortest syntax:** the launcher can parse a single-file `.go`-named shortest-syntax source. The parser implements the method-free route-name catalog, common event and text/slash matching, payload filters, modifiers, keyboard/poll/album shorthand, action sequences, and generated-metadata generic Telegram method dispatch. Schema-aware parsing/factory APIs validate against the fetched Telegram schema; the explicitly offline parser uses checked-in generated metadata.
- **Go API and Telegram boundary:** native handler/router helpers, context/reply and action helpers, aliases for common route constructors, generic `Bot.API` calls, method/parameter checks, recursive generated-object checks, semantic bounds for selected Telegram fields, request normalization for documented legacy aliases, upload path confinement, and HTTP multipart uploads are present. Validation is intentionally not a substitute for Telegram authorization, current chat state, or server-side enforcement.
- **Runtime and deployment primitives:** the Go runtime provides webhook and polling modes, worker queues and optional durable spool/retry/dead-letter handling, polling ownership/checkpoint primitives, health/readiness and Prometheus-format queue, webhook, polling, Telegram API, policy and uptime counters, mandatory webhook-secret checks, configurable TLS/mTLS, and reload of runtime-safe configuration. Polling readiness follows successful API responses; policy hooks run on both ingress paths, preserve the original positive update ID, and expose selected route labels on `Update.PolicyRoute()`. Shutdown drains workers for a bounded interval and then cancels cooperative handler contexts. Go-native policy/ACL and audit hooks exist. The systemd unit and environment example are Go-target deployment artifacts, not a complete deployment/configuration feature set.
- **Periodic scheduling:** `Bot.Scheduler()` exposes a Go-native interval scheduler that is started/stopped with `Serve`/`Start`. It is process-local and not wired to persisted scheduler settings or distributed coordination.
- **Go launcher:** normal user imports are preserved; the launcher injects only missing convenience imports/startup code. Third-party dependencies must be declared and resolved through ordinary Go module tooling.

## Known differences and limits

- Embedded language blocks (including `@language {}`), foreign-language dispatch, and architecture-specific Lua foreign blocks are **not supported**. A DSL declaration may be consumed to produce a focused out-of-scope diagnostic, but it does not run.
- Shortest-syntax predicates do not provide a complete routing/policy system. Go route predicates are Go APIs, not DSL syntax. Update decoding/context and placeholder access remain bounded by ll-go's Go update model.
- The Go route catalog does not create a dedicated named helper for every Telegram API method. Generic schema/generated-metadata dispatch and `Bot.API` cover unsupported convenience forms, subject to their validation and runtime boundaries.
- The runtime does not provide full cluster orchestration, cross-process membership/discovery and shared-queue guarantees, or all source-runner lifecycle and supervision behavior. Local/file-backed coordination is not equivalent to a distributed broker.
- API semantic validation covers selected deterministic constraints and structured objects. It cannot guarantee Telegram acceptance for stateful, permission-dependent, policy-dependent, or newly introduced API behavior; Telegram behavior can evolve with the live API schema.
- Configuration is environment/Go-struct based in this target; it is not compatible with every TOML setting used by other runtimes. TLS, retry, storage, deployment paths, and process supervision require target-appropriate operator configuration.

## Verification

Run `go test ./...`, `go vet ./...`, `gofmt` checks, and `git diff --check` from the Go repository root. Tests assert representative syntax/API/runtime behavior; they do not establish complete behavioral parity.
