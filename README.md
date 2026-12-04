# lazygram

Go Telegram bot runtime. Bot source files are ordinary `.go` files.

## Install from source

Install the launcher from the current `main` branch:

```sh
go install github.com/ll-tg/ll-go/src/launcher@main
```

For library use inside another Go module, use the Git branch as the dependency source:

```sh
go get github.com/ll-tg/ll-go@main
```
## Standalone entrypoints

The repository includes two independently runnable Go entrypoints. The checked-in
examples are zero-import: `main.go` and `bot.go` contain no runtime framework
import or module-loader statement. User entrypoints may declare normal Go imports
(including third-party packages) as needed. Each defines
`BuildBot() (*llgo.Bot, error)`, which configures and returns a bot without
starting it. The `ll-go` launcher creates a temporary build unit, injects the
required imports and a generated `main`, compiles it, and starts the returned
bot with `llgo.Run`. Authors do not write `main`, `Run`, `Start`, or other
startup code in a standalone entrypoint:

```sh
ll-go main.go
ll-go bot.go
```

The launcher preserves user import declarations and injects only missing
runtime convenience imports. Third-party libraries must be declared in the
entrypoint's Go module and resolved with ordinary Go module tooling (for
example, `go get example.com/package@version` followed by `go mod tidy`). The
launcher does not auto-install arbitrary packages. Library applications use
the same `go.mod`/`import` mechanisms directly.

From this repository, the equivalent commands are:

```sh
go run ./src/launcher src/launcher/main.go
go run ./src/launcher examples/bot/bot.go
```

Both `BuildBot` functions read `TELEGRAM_BOT_TOKEN` and use the runtime
defaults when optional settings are unset (`:8080`, `/telegram/webhook`,
webhook mode, 9 workers, and a queue of 1024). Local photo/document uploads
are disabled unless `LLGO_FILE_ROOT` configures their safe relative-path root.
The CLI entrypoint echoes
non-empty text messages. The example entrypoint replies with `Hello from Go.`.
Optional environment settings are documented in
config.env.example.

Webhook and polling ingress share a bounded, in-memory update-ID dedupe cache.
`LLGO_WEBHOOK_DEDUPE_TTL` (default `10m`, maximum `365d`) controls how long a
completed ID is retained; `LLGO_WEBHOOK_DEDUPE_CAPACITY` (default `100000`,
maximum `1000000`) caps all active and retained IDs. Zero selects the default;
negative or over-limit values reject configuration. Queued/handling IDs are
never evicted. When the cap is full, webhook ingress returns `503` for a new
ID, while polling stops before advancing its offset; the service does not evict
an unexpired ID to make room. Expiration is lazy on ingress, and
`llgo_webhook_dedupe_entries`, `llgo_webhook_dedupe_evictions_total`, and
`llgo_webhook_dedupe_capacity_rejections_total` expose cache size, TTL expiry,
and saturation. The cache is process-local and resets on restart, so it is not
a durable exactly-once guarantee. Existing worker retries can repeat handler
side effects if a handler reports an error after the effect occurred; handlers
should make external effects idempotent where needed.

The same launcher also auto-detects shortest-syntax DSL
written directly in a single file named `main.go` or `bot.go`. For example, a `main.go`
whose entire contents are `/start "Hello"` can be run with:

```sh
ll-go main.go
```

The raw DSL example is shortest-syntax-bot.go.
Run it from the repository root with `go run ./src/launcher examples/shortest-syntax-bot.go`
(or `ll-go examples/shortest-syntax-bot.go` after installing the launcher).
Although the file ends in `.go`, its contents are raw shortest DSL and the
launcher detects and parses it; it is not a Go source wrapper. Running the launcher starts the bot and requires a valid
`TELEGRAM_BOT_TOKEN`. Webhook mode also requires `TELEGRAM_WEBHOOK_SECRET`; the
runner reads transport, spool, polling, rate, and TLS settings from the same
`LLGO_*` environment variables documented in config.env.example. Set
`LLGO_MODE=polling` to use long polling instead. Parser-only verification
without starting Telegram is available through the shortest-syntax parser tests. Because `examples/` holds
raw DSL rather than compilable Go, the Go package suite excludes that directory:
run `go test . ./src/launcher ./lib/schema ./lib/storage`.

Shortest syntax has no embedded-language blocks or cross-language dispatch;
block declarations and `language:name` targets are rejected. Custom Go logic
belongs in ordinary Go source, where the launcher injects imports and starts
the bot. See Go-Syntax.md for the implemented
boundary and known runtime gaps. Ordinary Go `BuildBot` entrypoints and library
APIs continue to work as before.

Run the launcher for these files; raw `go run main.go`/`go run bot.go` cannot
provide file-scoped import injection and is therefore not supported. The
source files carry an internal build constraint so ordinary package builds do
not accidentally compile an uninjected entrypoint. Library applications may
continue to call `llgo.Run(ctx, bot)` directly, as shown in the quick start.

## Quick start

```go
package main

import (
    "context"
    "os"
    llgo "github.com/ll-tg/ll-go"
)

func main() {
    bot, err := llgo.New(
        llgo.Config{Token: os.Getenv("TELEGRAM_BOT_TOKEN")},
        llgo.Router(
            llgo.OnCommand("start", func(ctx context.Context, u llgo.Update, b *llgo.Bot) error {
                return b.Context(ctx, u).Reply("Welcome")
            }),
            llgo.Text("help", func(ctx context.Context, u llgo.Update, b *llgo.Bot) error {
                return b.SendMessage(ctx, u.Message.Chat.ID, "Help")
            }),
            llgo.On("callback_query", func(context.Context, llgo.Update, *llgo.Bot) error { return nil }),
        ),
    )
    if err != nil { panic(err) }
    defer bot.Close()
    if err := llgo.Run(context.Background(), bot); err != nil { panic(err) }
}
```

`Command`/`OnCommand`, `Text`/`OnText`, and `Event`/`On` are aliases. `Reply` maps to `sendMessage`; API calls accept camelCase and snake_case names. See API.md.

## Check

```sh
test -z "$(gofmt -l $(find . -name '*.go' -not -path './.git/*'))"
go test ./...
go vet ./...
go build ./...
```

`NewShortestBot` and `ParseShortestSyntaxWithSchema` use the validated in-memory schema for shortest DSL method/route argument validation; `ParseShortestSyntax` remains an offline compatibility parser using generated metadata. `schema.Fetch` and `Bot.CallWithSchema(nil, ...)` fetch on demand. No local JSON schema/catalog or schema persistence file is used, and failures do not fall back silently. Placeholder expansion supports arbitrary nested object paths and array selectors, and documented legacy API aliases normalize at the request boundary. Native Go now includes durable worker-boundary queues with replay, bounded retries and dead-letter records, filesystem leases for polling ownership, Go policy hooks, ACL/audit logging, and safe reloadable TLS/mTLS. The sole language exception is diagnostic acceptance of shortest-syntax language-block declarations and `@language {}` spelling; foreign blocks remain rejected and never execute. Remaining gaps include cluster orchestration, a generated named helper for every Telegram API route, and some advanced Telegram semantic validations; use `Bot.API` for unsupported fields. Telegram request/response JSON and JSON literals in the DSL remain protocol/grammar serialization. Application data belongs in developer-owned storage.
