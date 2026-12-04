# lazygram Go Interface

`ll-go` accepts either ordinary Go source or canonical shortest-syntax DSL directly in one file named `main.go` or `bot.go`. The launcher detects the DSL forms and runs the same source text through the in-repo parser; the `.go` suffix does not force Go parsing. No `.lz` sidecar or lazygram binary is required. A DSL file can be run as:

```sh
ll-go main.go
# or independently:
ll-go bot.go
```

Native Go entrypoints remain supported: each independently defines `BuildBot() (*llgo.Bot, error)`, and the launcher injects imports and `main`, then owns startup through `llgo.Run`. The entrypoint must not define `main` or call `Run`, `Start`, or `Serve`:

```sh
ll-go main.go
# or, independently:
ll-go bot.go
```

Go entrypoints may also declare ordinary imports, including third-party Go
packages. The launcher preserves these declarations and only injects missing
runtime convenience imports. Declare dependencies in the Go module that builds
the entrypoint (for this repository, `go.mod`); add them through normal Go
module workflows such as `go get example.com/package@version`, then run
`go mod tidy`. The launcher runs `go run` in the entrypoint's directory and
does not discover, download, or install arbitrary packages on its own. A file
run as a `go run main.go` command still cannot rely on this launcher's generated
startup code or import injection.

The repository contains Go examples at [`../../src/launcher/main.go`](../../src/launcher/main.go), [`../../examples/bot/bot.go`](../../examples/bot/bot.go), and a no-boilerplate DSL sample at [`../../examples/shortest/bot.go`](../../examples/shortest/bot.go). The DSL sample is run as `ll-go examples/shortest/bot.go`; it has no imports, helper file, `.lz` sidecar, or user-written bot startup code. This launcher convention does not change ordinary Go library usage; applications that build their own `main` may continue to call `llgo.Run(ctx, bot)` directly.

## Direct DSL mode

The parser is implemented in [`../../shortest.go`](../../shortest.go) and exported as `ParseShortestSyntax` / `NewShortestBot`. It parses exact text and slash routes, the canonical update-event names and `event:payload` filters, quoted replies with escaped or literal multiline content, JSON values, message modifiers in either order, `/send` keyboard shorthand, `/poll`, `/album`, typed media sequences, duplicate/unknown syntax diagnostics, and line numbers. All embedded-language blocks and `language:name` block targets are out of scope and rejected. The checked-in route-name catalog contains 192 slash routes from the canonical reference.

Example raw source:

```lz
/start "Hello {text}"
/send "Choose" [Yes:yes, No:no] mute HTML
callback_query:approve "Approved" alert
```

Run this content saved directly as `main.go` (or, independently, `bot.go`) with `ll-go main.go`. Local photo/document paths are resolved beneath `LLGO_FILE_ROOT` and retain the Go runtime's path safety checks. The DSL does not embed code blocks; use Go repository source when custom Go logic is needed.

### Reference-derived non-block feature checklist

Against the shared `Shortest-Syntax.md` reference and its complete example, ll-go currently supports: direct `.go` DSL entrypoints; exact slash and `text` routes; the canonical Telegram event routes and `event:payload` filters; escaped/multiline quoted replies; positional API actions with generated schema checks; bare atoms, numbers, booleans and JSON values; message modifiers in arbitrary order; `/send` keyboard shorthand; poll and album shorthand; typed media sequences with `|`; callback/inline-query response forms; bounded context placeholders; and safe local uploads for supported single-media actions. The checked-in route-name catalog contains all 192 reference slash routes. The extension remains `.go`, and the launcher injects the runtime and starts the bot.

This is an incomplete runtime port, not full parser/runtime parity. All embedded-language blocks are out of scope and rejected; custom Go logic belongs in the Go entrypoint/API, not DSL blocks. Runtime execution supports specialized common actions plus generated-schema generic API dispatch, but it is not the reference daemon's full Telegram API runtime. Telegram event decoding/context and payload extraction are bounded by the existing ll-go update model. The Go API provides native exact, regex, glob, and composable predicates through `TextEquals`, `TextRegex`, `TextGlob`, `All`, `Any`, `Not`, and `When` (`route_predicates.go`); these are Go APIs, not DSL route syntax or a full reference policy engine. Reference-daemon Lua-policy behavior and reference deployment/daemon configuration are not provided. These gaps are reported rather than silently falling back to another repository or runtime.

## Routes and payload filters

Compose ordered routes with `Router`; the first matching route claims the update. `Command("start", handler)` matches the complete `/start` payload; command arguments and `/start@bot` are not exact matches. `Text("hello", handler)` matches complete non-command message text. `Event("poll_answer", handler)` and `On("poll_answer", handler)` match any update with that event. The event set includes all canonical update names: `message`, `edited_message`, `channel_post`, `edited_channel_post`, `business_message`, `edited_business_message`, `callback_query`, `inline_query`, `chosen_inline_result`, `shipping_query`, `pre_checkout_query`, `my_chat_member`, `chat_member`, `chat_join_request`, `poll`, `poll_answer`, `message_reaction`, `message_reaction_count`, `chat_boost`, `removed_chat_boost`, `business_connection`, `purchased_paid_media`, `deleted_business_messages`, `guest_message`, `widget_query`, `shared_widget_query`, `managed_bot`, `subscription`, and `stopped_message_generation`.

```go
llgo.Router(
    llgo.Command("start", welcome),
    llgo.Text("help", help),
    llgo.EventField("callback_query", "data", "approve", approve),
    llgo.EventPayload("shipping_query", "order-42", shipping),
)
```

`EventField` filters one named bounded scalar from the update; `EventPayload` matches an extracted generic scalar such as `data`, `query`, `id`, `user_id`, `chat_id`, or `invoice_payload`. These are exact comparisons, not a predicate language. `Text` is for ordinary message text, not commands or callback data. `Command`/`OnCommand`, `Text`/`OnText`, and `Event`/`On` are Go API aliases, not extra source-language route spellings.

## Shortest idiomatic actions

Use the short action-named methods and typed values below instead of writing a `.lz` route. Go's `chatID` remains an explicit argument; when an action operates on the current update, use the update-aware helper.

```go
opts := llgo.Mute()
opts.ParseMode = llgo.HTML
opts.Pin = true
if err := bot.Send(ctx, chatID, "<b>Hello</b>", opts); err != nil { return err }

keyboard := llgo.Keyboard(llgo.Button("Yes", "yes"), llgo.Button("No", "no"))
if err := bot.Send(ctx, chatID, "Choose", llgo.MessageOptions{ReplyMarkup: keyboard}); err != nil { return err }

// Canonical caption-first media order; use a URL, Telegram file ID, or safe local path.
if err := bot.Photo(ctx, chatID, "A photo", "https://example.com/photo.jpg"); err != nil { return err }
if err := bot.Document(ctx, chatID, "Manual", "./assets/manual.pdf"); err != nil { return err }
if err := bot.Location(ctx, chatID, 16.8409, 96.1735, llgo.MessageOptions{}); err != nil { return err }
if err := bot.Poll(ctx, chatID, "Tea?", []string{"Yes", "No"}, true); err != nil { return err }
if err := bot.Album(ctx, chatID,
    llgo.MediaItem{Type: "photo", Media: "https://example.com/a.jpg"},
    llgo.MediaItem{Type: "video", Media: "BAACAg"},
); err != nil { return err }
```

`HTML`, `Markdown`/`MARKDOWN`, and `MarkdownV2`/`MARKDOWNV2` select parse modes. `Mute`, `Silent`, and `Quiet` suppress notifications; `Unmute` and `Notify` use the normal behavior. Modifier order has no meaning in Go: set the fields on `MessageOptions` in any order. In DSL mode, `/send "Choose" [Yes:yes] mute HTML pin` composes the keyboard shorthand with message modifiers. `Pin: true` sends the text, reads the returned message ID, and pins it; its pin notification follows `DisableNotification`.

`ReplyTo` and `ReplyCurrent` reply to the triggering message. The existing `Reply` method remains a compatibility-preserving direct send to the current chat. `Forward`/`ForwardCurrent` and `Copy`/`CopyCurrent` operate on the triggering message in its current chat when destination is `0`. `Edit` accepts updated text and two IDs, inferring the larger positive ID as chat ID; for explicit handling—including inline message IDs—prefer `EditMessageText` or the `Edit` inline-ID argument. `AnswerCallbackQuery` and `AnswerInlineQuery` use the query IDs from the update; an empty inline results slice is valid. `Webhook`, `Off`, `Updates`, `Ban`, `BanCurrent`, and `Count` are typed shortcuts for those API actions. These methods do not change the daemon's configured polling/webhook mode.

`MessageOptions` supports parse mode, notification suppression, protect-content, reply parameters, keyboard markup, and pinning. `Keyboard`/`Button` create a one-row inline keyboard for `[Label:callback, ...]`. `Album` accepts 2–10 URL or Telegram file-ID entries; photo/video entries may mix, while audio and document groups must each be homogeneous.

## General Telegram API actions and positional order

`Bot.API(ctx, method, params, out)` remains the complete escape hatch for all Telegram methods and parameters. Method names may be Telegram camelCase or snake_case aliases. `Call` provides concise positional profiles for common actions, with chat ID first in Go; photo/document take caption before media, and location takes latitude before longitude. `CallWithSchema` maps positional arguments for methods in a `*schema.Document`; when passed `nil`, it fetches the authoritative `https://raw.githubusercontent.com/ll-tg/api/main/api.min.json` schema for that call. The response is bounded, validated, and held only in memory; no schema/catalog JSON is checked into or persisted by ll-go. Arguments follow the remote schema's parameter order and `nil` skips an optional position. `ValidateParameters` validates against a supplied schema. A network outage, malformed upstream version, or incompatible schema returns an error; the operation does not silently fall back to a local catalog. `Actions` executes closures in order and stops at the first error.

## Placeholders

`Expand(value, update)` substitutes the canonical placeholders in one pass. Supported fields include `{text}`, `{chat_id}`, `{callback_query_id}`, `{inline_query_id}`, `{shipping_query_id}`, `{pre_checkout_query_id}`, `{event_id}`, `{update_id}`, `{user_id}`, `{message_id}`, `{data}`, `{query}`, `{invoice_payload}`, and event-specific ID names such as `{poll_id}` when present. Arbitrary nested paths and zero-based array selectors are also supported, for example `{message.chat.id}` and `{message.entities[0].type}`. A missing field or path returns an error. Inserted update text is not rescanned for nested placeholders.

## Local uploads and configuration

HTTP(S) URLs and bare Telegram file IDs are sent as references. A path-like photo/document/media argument is uploaded as multipart data only beneath `Config.FileRoot` (also configurable as `LLGO_FILE_ROOT` by the sample standalone entrypoint). Local upload paths must be relative; absolute paths, `..` traversal, symlink escapes, non-regular files, and files larger than 16 MiB are rejected. Local uploads remain disabled until a root is configured. Album helpers also support local multipart entries, including mixed photo/video groups and homogeneous audio/document groups; all entries use the same path and size checks.

Runtime/daemon settings (token, webhook or polling mode, workers, queues, retries, TLS, spool and offsets) remain in `Config`/environment variables; they are not bot-source statements. See [`../../configs/config.env.example`](../../configs/config.env.example).

## Compatibility and known gaps

The native Go API preserves normal library use and does not require `.lz`. `NewShortestBot` fetches and validates the authoritative in-memory schema and passes it to the DSL parser; `ParseShortestSyntaxWithSchema` accepts a supplied document for deterministic offline use. Method availability, schema-defined route/positional metadata, required arguments, and excess argument checks in this path follow that document. Schema transport is bounded, version/shape checked, and never cached or written to disk. The legacy `ParseShortestSyntax` entry point remains an offline compatibility parser using generated metadata. Route filtering is exact and bounded; there is no regex/glob or compound predicate language. Native Go policy hooks, durable worker queues, bounded retries, dead-letter replay records, polling leases, ACL/audit logging, and reloadable TLS/mTLS are available through the Go API. Full reference-daemon cluster orchestration, a generated named helper for every canonical API route, and some advanced Telegram semantic validations remain outside this port. Documented Telegram aliases such as `kickChatMember` and `getChatMembersCount` normalize to their current canonical methods. The sole language compatibility exception is diagnostic acceptance of embedded-language block declarations and `@language {}` syntax; foreign blocks and targets are rejected and never executed. For unsupported typed shortcuts or advanced Telegram fields, use `Bot.API` with explicit method and parameters.

Run native checks with `go test ./...`, `go vet ./...`, and `go build ./...`.

## Configuration and operations

The exported configuration includes `TelegramRequestsPerSecond` and `PolicyRateCapacity` in addition to the values shown in the sample environment file. `LLGO_METRICS_PATH` controls the metrics endpoint path; expose it only through the intended trusted network boundary. Polling uses a lease, and spool, checkpoint, and dead-letter paths must not overlap. Graceful reload keeps the active configuration until the replacement validates successfully.

The authoritative runtime configuration is the combination of `configs/config.env.example`, launcher environment mapping, and the exported Go configuration type. When adding a deployment setting, update all three surfaces and add an integration test for its default and validation behavior.
