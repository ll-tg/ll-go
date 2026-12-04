# lazygram Go API

All bot behavior is ordinary Go.

## Standalone entrypoints

The launcher accepts either one `main.go` source or one `bot.go` source independently. Each file defines `BuildBot() (*llgo.Bot, error)`; the launcher injects the imports and `main`, then starts the returned bot through `llgo.Run`. Do not define `main` or call `Run`/`Start`/`Serve` in the entrypoint:

```sh
ll-go main.go
# alternatively, by itself:
ll-go bot.go
```

From this repository, run `go run ./src/launcher src/launcher/main.go` or `go run ./src/launcher examples/bot/bot.go`. The standalone source files do not depend on each other. Ordinary library programs may still define their own `main` and use `llgo.Run` directly.

## Native routes

Use `Router` with `New`. Routes run in declaration order and the first matching route claims the update:

```go
bot, err := llgo.New(llgo.Config{Token: os.Getenv("TELEGRAM_BOT_TOKEN")}, llgo.Router(
    llgo.Command("start", welcome),
    llgo.Text("help", help),
    llgo.Event("callback_query", handleCallback),
    llgo.EventField("callback_query", "data", "approve", approve),
))
```

`Command("start", handler)` matches the entire `/start` message, not command arguments or `/start@bot`. `Text("hello", handler)` matches the complete non-command message text. `Event`/`On` match all supported Telegram update event families. `EventField(event, field, value, handler)` and `EventPayload(event, value, handler)` provide exact comparisons against bounded extracted scalar fields. The aliases `Command`/`OnCommand`, `Text`/`OnText`, and `Event`/`On` are Go API names, not DSL spellings.

## Actions

Common shortest-syntax actions have typed Go names: `Send`/`SendText`, `Photo`, `Document`, `Location`, `Poll`, `Album`, `Edit`, `ReplyTo`/`ReplyCurrent`, `Forward`, `Copy`, `Webhook`, `Off`, `Updates`, `Ban`, and `Count`. The existing `Reply` helper remains a direct send to the current chat for compatibility; use `ReplyTo` or `ReplyCurrent` to attach `reply_parameters` to the triggering message. Use `MessageOptions` for parse modes, notification suppression, pinning, protect-content, reply parameters, and keyboards. `Mute`, `Silent`, `Quiet`, `Unmute`, and `Notify` are notification helper aliases. `Keyboard(Button(...))` builds a single-row label/callback keyboard. `AnswerCallbackQuery` and `AnswerInlineQuery` use the query IDs in an update; empty inline result lists are allowed.

Photo/document helper order is caption then media. URLs and Telegram file IDs are sent by reference; local photo/document paths require `Config.FileRoot` (or `LLGO_FILE_ROOT` in the sample standalone source), and must be relative, inside that root, regular, and no larger than 16 MiB. Absolute paths, traversal, and symlink escapes are rejected. `Album` supports 2–10 URL, Telegram file-ID, or `Config.FileRoot`-relative local-file entries. Local entries are uploaded as multipart attachments; the same media-mixing rules and per-file path and size checks apply.

`Bot.API(ctx, method, params, out)` supports all Telegram methods and fields, accepting camelCase or snake_case method names and documented legacy aliases. `Call` offers positional profiles for common operations. `CallWithSchema` maps positional values against a caller-supplied `*schema.Document`; when the document is nil it fetches and validates the authoritative upstream schema in memory. `Expand` applies standard and arbitrary nested object/array placeholder paths once and errors for unavailable values. `Actions` runs actions in order and stops on first failure. See [`Go-Syntax.md`](Go-Syntax.md) for examples and semantic details.

## Lifecycle, durability, policy, and limitations

`Start(ctx)` aliases `Serve(ctx)`; `Stop()` requests graceful shutdown; `Reload(config)` updates runtime-safe fields. A running bot cannot switch between polling and webhook mode through reload; stop and start it to change transports. Shutdown drains the worker queue for up to ten seconds, then cancels handler contexts; handlers should honor cancellation. Standalone bot source does not need to invoke lifecycle methods—the launcher owns startup.

Register periodic work before `Start`/`Serve` with `bot.Scheduler().Add(llgo.ScheduledTask{Every: time.Minute, Run: func(ctx context.Context) error { return refresh(ctx) }})`; `Add` returns false for invalid tasks or after scheduler startup. The bot starts the process-local interval scheduler with its lifecycle and cancels it during shutdown, waiting for active callbacks; task callbacks should honor their context. This helper is process-local and does not provide persisted scheduler configuration or cross-process coordination.

Native Go also exposes `RuntimeQueue` (durable replay), `WorkerPool` (bounded retries), `DeadLetterQueue`, `LeaseCoordinator`, `PolicyHooks`, `AuditLog`, `ACL`, and `ReloadingTLSConfig`. These are ordinary Go APIs and do not introduce a second runtime or implementation language. `PolicyHooks` run on both webhook and polling ingress, can transform or deny updates, and may not alter the original Telegram `update_id`; denied polled updates advance the original offset rather than being retried forever. Accepted route labels are available to application dispatch through `Update.PolicyRoute()` and survive durable spool/replay. All outbound Telegram API methods, including multipart uploads, share a per-bot request pacer; `Config.TelegramRequestsPerSecond` sets the request-start rate and defaults to 30 requests per second per client. HTTP/API 429 responses are retried up to `Config.Telegram429MaxRetries` additional times (default 3); each retry waits for Telegram's `retry_after` delay and then reserves a request slot through the same pacer. The implementation retries only confirmed rate-limit rejections, not ambiguous network failures that could repeat a side effect. `Bot.API` accepts method names and parameter objects directly, but its semantic checks remain a bounded subset rather than a complete mirror of every current Bot API constraint. Use explicit Go APIs and `Bot.API` where needed; see [`Go-Syntax.md`](Go-Syntax.md) for the implementation scope and limitations. Runtime mode and deployment options (polling/webhook, queueing, retries, TLS, offsets and storage) are configured separately through `Config`; no source action changes daemon mode.
