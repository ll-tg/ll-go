package llgo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ll-tg/ll-go/lib/schema"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// ShortestProgram is the parsed form of the canonical lazygram shortest DSL.
// It is a self-contained representation for Go callers.
type ShortestProgram struct {
	Routes []ShortestRoute
	Blocks []ShortestBlock
}

type ShortestRoute struct {
	Pattern                 string
	Payload                 string
	Line                    int
	Text                    string
	Method                  string
	Args                    []any
	Modifiers               MessageOptions
	PollParseMode           ParseMode
	PollDisableNotification *bool
	Alert                   bool
	Pin                     bool
	Keyboard                any
	BlockLanguage           string
	BlockName               string
	Sequence                []ShortestAction
	SchemaParameters        []string
	SchemaRequired          []string
}

type ShortestAction struct {
	Method string
	Args   []any
}

type ShortestBlock struct {
	Language string
	Name     string
	Requires []string
	Source   string
	Line     int
}

type ShortestDiagnostic struct {
	Line    int
	Message string
}

func (d ShortestDiagnostic) Error() string { return fmt.Sprintf("line %d: %s", d.Line, d.Message) }

type shortestEventSet = map[string]bool

var shortestEvents = shortestEventSet{
	"message": true, "edited_message": true, "channel_post": true, "edited_channel_post": true,
	"business_message": true, "edited_business_message": true, "callback_query": true, "inline_query": true,
	"chosen_inline_result": true, "shipping_query": true, "pre_checkout_query": true, "my_chat_member": true,
	"chat_member": true, "chat_join_request": true, "poll": true, "poll_answer": true, "message_reaction": true,
	"message_reaction_count": true, "chat_boost": true, "removed_chat_boost": true, "business_connection": true,
	"purchased_paid_media": true, "deleted_business_messages": true, "guest_message": true, "widget_query": true,
	"shared_widget_query": true, "managed_bot": true, "subscription": true, "stopped_message_generation": true,
}

const shortestHostLanguage = "go"

var shortestForeignLanguages = map[string]bool{
	"lua": true, "rs": true, "rb": true, "py": true,
	"cpp": true, "js": true, "ts": true,
}

// The route names are synchronized with lazygram/docs/Shortest_Syntax.md's generated catalog.
var shortestCatalog = strings.Fields(`/album /all-chat-messages /all-forum-topic-messages /all-general-forum-topic-messages /all-message-reactions /animation /approve-chat-join-request /approve-suggested-post /audio /available-gifts /ban /ban-chat-sender-chat /business-account-bio /business-account-gift /business-account-gift-settings /business-account-gifts /business-account-name /business-account-star-balance /business-account-stars /business-account-username /business-connection /business-message /business-messages /chat-action /chat-administrator-custom-title /chat-administrators /chat-description /chat-gifts /chat-join-request-query /chat-join-request-web-app /chat-member-tag /chat-permissions /chat-share-theme-backdrops /chat-title /chat-verification /checklist /close /close-forum-topic /close-general-forum-topic /contact /copy /copy-messages /count /create-chat-invite-link /create-chat-subscription-invite-link /create-forum-topic /custom-emoji-sticker-set-thumbnail /custom-emoji-stickers /decline-chat-join-request /decline-suggested-post /delete-chat-photo /delete-chat-sticker-set /delete-forum-topic /delete-message-reaction /delete-messages /delete-my-commands /delete-sticker-set /delete-story /dice /document /edit /edit-chat-invite-link /edit-chat-subscription-invite-link /edit-forum-topic /edit-general-forum-topic /edit-message-live-location /edit-story /ephemeral-message /ephemeral-message-caption /ephemeral-message-media /ephemeral-message-reply-markup /ephemeral-message-text /export-chat-invite-link /file /forum-topic-icon-stickers /forward /forward-messages /game /game-high-scores /game-score /get-chat /get-chat-member /get-chat-menu-button /get-managed-bot-access-settings /get-managed-bot-token /get-my-commands /get-my-default-administrator-rights /get-my-description /get-my-name /get-my-short-description /get-sticker-set /gift-to-stars /guest-query /hide-general-forum-topic /invoice /invoice-link /leave-chat /live-photo /location /me /message /message-caption /message-checklist /message-draft /message-media /message-reply-markup /message-widget-data /my-settings /my-star-balance /new-sticker-set /off /out /paid-media /passport-data-errors /photo /pin-chat-message /poll /post-story /pre-checkout-query /premium-subscription /prepared-inline-message /prepared-keyboard-button /promote-chat-member /remove-business-account-profile-photo /remove-my-profile-photo /reopen-forum-topic /reopen-general-forum-topic /replace-managed-bot-token /repost-story /restrict-chat-member /revoke-chat-invite-link /rich-message /rich-message-draft /send /send-gift /set-business-account-profile-photo /set-chat-menu-button /set-chat-photo /set-chat-sticker-set /set-managed-bot-access-settings /set-message-reaction /set-my-commands /set-my-default-administrator-rights /set-my-description /set-my-name /set-my-profile-photo /set-my-short-description /shared-widget /shared-widget-data /shipping-query /star-payment /star-transactions /sticker /sticker-emoji-list /sticker-file /sticker-from-set /sticker-in-set /sticker-keywords /sticker-mask-position /sticker-position-in-set /sticker-set-thumbnail /sticker-set-title /sticker-to-set /stop-message-live-location /stop-poll /transfer-gift /unban-chat-member /unban-chat-sender-chat /unhide-general-forum-topic /unique-gift /unpin-chat-message /updates /upgrade-gift /user /user-chat-boosts /user-emoji-status /user-gifts /user-personal-chat-messages /user-profile-audios /user-profile-photos /user-star-subscription /user-verification /venue /verify-chat /video /video-note /voice /web-app-query /webhook /webhook-info /widget /widget-query`)
var shortestRouteSet = func() map[string]bool {
	m := map[string]bool{}
	for _, v := range shortestCatalog {
		m[v] = true
	}
	return m
}()

// ShortestRouteCatalog returns a copy of the generated canonical slash-route names.
func ShortestRouteCatalog() []string { return append([]string(nil), shortestCatalog...) }

// ParseShortestSyntax parses with checked-in generated Go metadata. This is an
// explicit offline library mode; executable DSL launchers use remote schema.
func ParseShortestSyntax(source string) (*ShortestProgram, error) {
	shortestSchemaParseMu.Lock()
	defer shortestSchemaParseMu.Unlock()
	return parseShortestSyntax(source, nil)
}

// ParseShortestSyntaxWithSchema validates API calls against a supplied schema.
func ParseShortestSyntaxWithSchema(source string, doc *schema.Document) (*ShortestProgram, error) {
	if err := schema.Validate(doc); err != nil {
		return nil, err
	}
	shortestSchemaParseMu.Lock()
	defer shortestSchemaParseMu.Unlock()
	oldMethods, oldParams, oldReq, oldCatalog, oldSet := shortestGeneratedMethods, shortestGeneratedParameters, shortestGeneratedRequired, shortestCatalog, shortestRouteSet
	methods := make(map[string]string, len(oldMethods)+len(doc.Methods))
	for k, v := range oldMethods {
		methods[k] = v
	}
	params := make(map[string][]string, len(oldParams)+len(doc.Methods))
	for k, v := range oldParams {
		params[k] = v
	}
	required := make(map[string][]string, len(oldReq)+len(doc.Methods))
	for k, v := range oldReq {
		required[k] = v
	}
	catalog := append([]string(nil), oldCatalog...)
	routeSet := make(map[string]bool, len(oldSet)+len(doc.Methods))
	for k, v := range oldSet {
		routeSet[k] = v
	}
	for _, m := range doc.Methods {
		route := "/" + camelToKebab(m.Name)
		methods[route] = m.Name
		names := make([]string, len(m.Parameters))
		var req []string
		for i, p := range m.Parameters {
			names[i] = p.Name
			if p.Required {
				req = append(req, p.Name)
			}
		}
		params[m.Name] = names
		required[m.Name] = req
		if !routeSet[route] {
			catalog = append(catalog, route)
			routeSet[route] = true
		}
	}
	shortestGeneratedMethods, shortestGeneratedParameters, shortestGeneratedRequired, shortestCatalog, shortestRouteSet = methods, params, required, catalog, routeSet
	defer func() {
		shortestGeneratedMethods, shortestGeneratedParameters, shortestGeneratedRequired, shortestCatalog, shortestRouteSet = oldMethods, oldParams, oldReq, oldCatalog, oldSet
	}()
	return parseShortestSyntax(source, doc)
}

var shortestSchemaParseMu sync.Mutex

func camelToKebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r + ('a' - 'A'))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func shortestSchemaTypeAccepts(typeName string, value any) bool {
	for _, part := range strings.Split(typeName, " | ") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "Array of ") {
			items, ok := value.([]any)
			if !ok {
				continue
			}
			itemType := strings.TrimSpace(strings.TrimPrefix(part, "Array of "))
			valid := true
			for _, item := range items {
				if !shortestSchemaTypeAccepts(itemType, item) {
					valid = false
					break
				}
			}
			if valid {
				return true
			}
			continue
		}
		switch part {
		case "", "Any":
			return true
		case "String":
			if _, ok := value.(string); ok {
				return true
			}
		case "Integer":
			switch value.(type) {
			case int, int64:
				return true
			case float64:
				if n, ok := value.(float64); ok && !math.IsInf(n, 0) && !math.IsNaN(n) && math.Trunc(n) == n {
					return true
				}
			}
		case "Float":
			switch value.(type) {
			case float64, int, int64:
				return true
			}
		case "Boolean":
			if _, ok := value.(bool); ok {
				return true
			}
		default:
			switch value.(type) {
			case map[string]any:
				return true
			}
		}
	}
	return false
}

func parseShortestSyntax(source string, doc *schema.Document) (*ShortestProgram, error) {
	p := &ShortestProgram{}
	lines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	seenRoutes := map[string]bool{}
	var diagnostics []string
	for i := 0; i < len(lines); {
		raw := strings.TrimSpace(lines[i])
		line := i + 1
		if raw == "" || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "#") {
			i++
			continue
		}
		if strings.HasPrefix(raw, "@") {
			block, next, err := parseShortestBlock(lines, i)
			if err != nil {
				diagnostics = append(diagnostics, fmt.Sprintf("line %d: %v", line, err))
				i = next
				continue
			}
			// ll-go accepts only Go repository source; the shortest DSL has no
			// embedded-language facility. Consume the declaration for a focused
			// diagnostic, but never treat it as an executable permission target.
			diagnostics = append(diagnostics, fmt.Sprintf("line %d: language blocks are out of scope for ll-go", line))
			_ = block
			i = next
			continue
		}
		stmt, next := collectShortestStatement(lines, i)
		route, err := parseShortestRoute(stmt, line)
		if err != nil {
			diagnostics = append(diagnostics, fmt.Sprintf("line %d: %v", line, err))
			i = next
			continue
		}
		if doc != nil && route.Method != "" && route.Pattern != "/send" && route.Pattern != "/photo" && route.Pattern != "/document" && route.Pattern != "/location" && route.Pattern != "/edit" && route.Pattern != "/poll" && route.Pattern != "/album" && route.Pattern != "/reply" {
			var method *schema.Method
			for j := range doc.Methods {
				if canonicalMethod(doc.Methods[j].Name) == canonicalMethod(route.Method) {
					method = &doc.Methods[j]
					break
				}
			}
			if method == nil {
				diagnostics = append(diagnostics, fmt.Sprintf("line %d: method %q is not in supplied Telegram schema", line, route.Method))
				i = next
				continue
			}
			route.SchemaParameters = make([]string, len(method.Parameters))
			positionalParameters := method.Parameters
			if len(positionalParameters) > 1 {
				for _, parameter := range positionalParameters {
					if parameter.Name == "chat_id" {
						filtered := make([]schema.Parameter, 0, len(positionalParameters)-1)
						for _, candidate := range positionalParameters {
							if candidate.Name != "chat_id" {
								filtered = append(filtered, candidate)
							}
						}
						positionalParameters = filtered
						break
					}
				}
			}
			requiredIndex := -1
			for j, p := range method.Parameters {
				route.SchemaParameters[j] = p.Name
			}
			for j, p := range positionalParameters {
				if j < len(route.Args) {
					if route.Args[j] == nil && p.Required {
						diagnostics = append(diagnostics, fmt.Sprintf("line %d: %s required parameter %q cannot be null", line, route.Pattern, p.Name))
					} else if route.Args[j] != nil && !shortestSchemaTypeAccepts(p.Type, route.Args[j]) {
						diagnostics = append(diagnostics, fmt.Sprintf("line %d: %s parameter %q expects %s", line, route.Pattern, p.Name, p.Type))
					}
				}
				if p.Required {
					route.SchemaRequired = append(route.SchemaRequired, p.Name)
					if j > requiredIndex {
						requiredIndex = j
					}
				}
			}
			if len(route.Args) > len(positionalParameters) {
				diagnostics = append(diagnostics, fmt.Sprintf("line %d: %s accepts at most %d positional value(s), got %d", line, route.Pattern, len(positionalParameters), len(route.Args)))
			}
			if len(route.Args) <= requiredIndex {
				diagnostics = append(diagnostics, fmt.Sprintf("line %d: %s requires at least %d positional value(s)", line, route.Pattern, requiredIndex+1))
			}
		}
		key := route.Pattern
		if route.Payload != "" {
			key += ":" + route.Payload
		}
		if seenRoutes[key] {
			diagnostics = append(diagnostics, fmt.Sprintf("line %d: duplicate route: %s", line, key))
		}
		seenRoutes[key] = true
		p.Routes = append(p.Routes, route)
		i = next
	}
	if len(diagnostics) > 0 {
		return nil, errors.New(strings.Join(diagnostics, "\n"))
	}
	return p, nil
}

func collectShortestStatement(lines []string, start int) (string, int) {
	var b strings.Builder
	quoted, escaped := false, false
	stack := []rune{}
	for i := start; i < len(lines); i++ {
		if i > start {
			b.WriteByte('\n')
		}
		b.WriteString(lines[i])
		for _, r := range lines[i] {
			if escaped {
				escaped = false
				continue
			}
			if quoted {
				if r == '\\' {
					escaped = true
				} else if r == '"' {
					quoted = false
				}
				continue
			}
			if r == '"' {
				quoted = true
				continue
			}
			switch r {
			case '[', '{', '(':
				stack = append(stack, r)
			case ']', ')', '}':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
		if !quoted && len(stack) == 0 {
			return b.String(), i + 1
		}
	}
	return b.String(), len(lines)
}
func parseShortestBlock(lines []string, start int) (ShortestBlock, int, error) {
	line := start + 1
	decl := lines[start]
	open := strings.Index(decl, "{")
	if open < 0 {
		return ShortestBlock{}, start + 1, fmt.Errorf("block must be @language name [requires package, ...] {")
	}
	head := strings.Fields(strings.TrimSpace(decl[:open]))
	if len(head) < 2 || !strings.HasPrefix(head[0], "@") {
		return ShortestBlock{}, start + 1, fmt.Errorf("block must be @language name [requires package, ...] {")
	}
	lang, name := strings.TrimPrefix(head[0], "@"), head[1]
	if lang != shortestHostLanguage {
		if shortestForeignLanguages[lang] {
			return ShortestBlock{}, start + 1, fmt.Errorf("language blocks are out of scope for ll-go (foreign language %q)", lang)
		}
		return ShortestBlock{}, start + 1, fmt.Errorf("unsupported language block %q", lang)
	}
	if strings.ContainsAny(name, " \t,:{}") || name == "" {
		return ShortestBlock{}, start + 1, fmt.Errorf("invalid language block name")
	}
	rest := strings.TrimSpace(strings.TrimSuffix(strings.Join(head[2:], " "), "{"))
	var req []string
	if rest != "" {
		if !strings.HasPrefix(rest, "requires ") {
			return ShortestBlock{}, start + 1, fmt.Errorf("block dependencies must use requires package, package")
		}
		for _, v := range strings.Split(strings.TrimSpace(strings.TrimPrefix(rest, "requires ")), ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				return ShortestBlock{}, start + 1, fmt.Errorf("block dependencies must use requires package, package")
			}
			for _, old := range req {
				if old == v {
					return ShortestBlock{}, start + 1, fmt.Errorf("duplicate block dependency %q", v)
				}
			}
			req = append(req, v)
		}
	}
	var body strings.Builder
	depth := 0
	quote := rune(0)
	esc := false
	begun := false
	for i := start; i < len(lines); i++ {
		s := lines[i]
		from := 0
		if i == start {
			from = open + 1
		}
		var close = -1
		for j, r := range s[from:] {
			if quote != 0 {
				if esc {
					esc = false
				} else if r == '\\' {
					esc = true
				} else if r == quote {
					quote = 0
				}
				continue
			}
			if r == '"' || r == '\'' || r == '`' {
				quote = r
				continue
			}
			if r == '/' && j+1 < len(s[from:]) && s[from:][j+1] == '/' {
				break
			}
			if r == '{' {
				depth++
				begun = true
			} else if r == '}' {
				if depth == 0 {
					close = from + j
					break
				}
				depth--
			}
		}
		end := len(s)
		if close >= 0 {
			end = close
		}
		part := s[from:end]
		if begun || strings.TrimSpace(part) != "" {
			if body.Len() > 0 {
				body.WriteByte('\n')
			}
			body.WriteString(part)
		}
		if close >= 0 {
			trailing := strings.TrimSpace(s[close+1:])
			if trailing != "" && !strings.HasPrefix(trailing, "//") {
				return ShortestBlock{}, i + 1, fmt.Errorf("unexpected content after block")
			}
			return ShortestBlock{Language: lang, Name: name, Requires: req, Source: body.String(), Line: line}, i + 1, nil
		}
	}
	return ShortestBlock{}, len(lines), fmt.Errorf("unterminated block")
}

func parseShortestRoute(stmt string, line int) (ShortestRoute, error) {
	r := ShortestRoute{Line: line}
	stmt = strings.TrimSpace(stmt)
	cut := strings.IndexFunc(stmt, unicode.IsSpace)
	token, rest := stmt, ""
	if cut >= 0 {
		token, rest = stmt[:cut], strings.TrimSpace(stmt[cut:])
	}
	if token == "" || strings.ContainsAny(token, "{}()[]") {
		return r, fmt.Errorf("expected route or language block")
	}
	if strings.HasPrefix(token, "event:") {
		return r, fmt.Errorf("event: prefixes are not canonical; use the direct event name")
	}
	r.Pattern = token
	if strings.HasPrefix(token, "/") {
		if !shortestRouteSet[token] && !strings.HasPrefix(rest, "\"") && !isBlockTarget(rest) { /* defer unknown-route diagnosis until action parsing */
		}
	} else {
		if strings.Contains(token, ":") {
			a := strings.SplitN(token, ":", 2)
			if !shortestEvents[a[0]] || a[1] == "" {
				return r, fmt.Errorf("unknown event or empty payload filter %q", token)
			}
			r.Pattern = a[0]
			r.Payload = a[1]
		} else if !shortestEvents[token] && token != "text" {
			return r, fmt.Errorf("unknown route or event %q", token)
		}
	}
	if rest == "" {
		if strings.HasPrefix(token, "/") {
			r.Method = shortestMethod(token)
			if r.Method == "" {
				return r, fmt.Errorf("API method mapping unavailable for route %q", token)
			}
			if min := shortestRequiredArgs(r.Method); min > 0 {
				return r, fmt.Errorf("%s requires at least %d positional value(s)", token, min)
			}
			return r, nil
		}
		if shortestEvents[r.Pattern] {
			return r, nil
		}
		return r, fmt.Errorf("route requires a reply or block target")
	}
	if strings.Contains(rest, ">") || strings.Contains(rest, "=>") {
		return r, fmt.Errorf("legacy route separators are not supported")
	}
	if r.Pattern == "callback_query" {
		vals, e := shortestTokens(rest)
		if e != nil || len(vals) < 1 || len(vals) > 2 {
			return r, fmt.Errorf("callback_query expects quoted text [alert]")
		}
		if _, ok := vals[0].(string); !ok || !strings.HasPrefix(strings.TrimSpace(rest), "\"") {
			return r, fmt.Errorf("callback_query reply text must be quoted")
		}
		r.Text = vals[0].(string)
		r.Method = "answerCallbackQuery"
		r.Args = []any{r.Text}
		if len(vals) == 2 {
			if !strings.EqualFold(fmt.Sprint(vals[1]), "alert") {
				return r, fmt.Errorf("callback_query accepts only the alert modifier")
			}
			r.Alert = true
		}
		return r, nil
	}
	if r.Pattern == "inline_query" {
		v, e := parseShortestValue(rest)
		if e != nil {
			return r, e
		}
		a, ok := v.([]any)
		if !ok || len(a) > 50 {
			return r, fmt.Errorf("inline_query expects a JSON array with 0–50 results")
		}
		r.Method = "answerInlineQuery"
		r.Args = []any{a}
		return r, nil
	}
	if parts, e := splitTop(rest, '|'); e == nil && len(parts) > 1 {
		if len(parts) < 2 {
			return r, fmt.Errorf("malformed media sequence")
		}
		firstText, modifierText, e := parseQuotedHead(parts[0])
		if e != nil {
			return r, fmt.Errorf("sequence starts with a quoted message: %w", e)
		}
		mods, e := parseShortModifiers(modifierText)
		if e != nil {
			return r, e
		}
		r.Text, r.Modifiers, r.Pin = firstText, mods, mods.Pin
		for i, part := range parts {
			if i == 0 {
				r.Sequence = append(r.Sequence, ShortestAction{Method: "sendMessage", Args: []any{firstText}})
				continue
			}
			a, e := parseTypedMedia(part)
			if e != nil {
				return r, e
			}
			r.Sequence = append(r.Sequence, a)
		}
		return r, nil
	}
	if strings.HasPrefix(rest, "\"") && (!strings.HasPrefix(r.Pattern, "/") || r.Pattern == "/send" || !shortestRouteSet[r.Pattern]) {
		v, remain, e := parseQuotedHead(rest)
		if e != nil {
			return r, e
		}
		r.Text = v
		mods, e := parseShortModifiers(remain)
		if e != nil {
			return r, e
		}
		r.Modifiers = mods
		r.Pin = mods.Pin
		if r.Pattern == "/send" {
			r.Method = "sendMessage"
			r.Args = []any{v}
		}
		return r, nil
	}
	if lang, name, ok := parseBlockTarget(rest); ok {
		return r, fmt.Errorf("language block targets are out of scope for ll-go (%s:%s)", lang, name)
	}
	if _, ok := foreignBlockTarget(rest); ok {
		return r, fmt.Errorf("language block targets are out of scope for ll-go (%s)", rest)
	}
	if r.Pattern == "callback_query" || r.Pattern == "inline_query" {
		return r, fmt.Errorf("invalid event response")
	}
	if strings.HasPrefix(r.Pattern, "/") {
		if !shortestRouteSet[r.Pattern] {
			return r, fmt.Errorf("unknown API route %q", r.Pattern)
		}
		r.Method = shortestMethod(r.Pattern)
		if r.Method == "" {
			return r, fmt.Errorf("API method mapping unavailable for route %q", r.Pattern)
		}
		if r.Pattern == "/poll" {
			q, tail, e := parseQuotedHead(rest)
			if e != nil {
				return r, fmt.Errorf("poll question must be quoted: %w", e)
			}
			tail = strings.TrimSpace(tail)
			close := shortestBracketEnd(tail)
			if !strings.HasPrefix(tail, "[") || close < 0 {
				return r, fmt.Errorf("poll options must use [option, ...]")
			}
			parts, e := splitTop(tail[1:close], ',')
			if e != nil || len(parts) < 2 || len(parts) > 10 {
				return r, fmt.Errorf("poll requires 2–10 options")
			}
			opts := make([]string, 0, len(parts))
			for _, part := range parts {
				v, e := parseShortestValue(part)
				if e != nil {
					return r, e
				}
				label, ok := v.(string)
				if !ok {
					return r, fmt.Errorf("poll options must be strings")
				}
				opts = append(opts, label)
			}
			extra, e := shortestTokens(strings.TrimSpace(tail[close+1:]))
			if e != nil {
				return r, e
			}
			var positional []any
			for _, value := range extra {
				name, normalized, ok := shortestPollModifier(fmt.Sprint(value))
				if !ok {
					positional = append(positional, value)
					continue
				}
				switch name {
				case "question_parse_mode":
					if r.PollParseMode != "" {
						return r, fmt.Errorf("duplicate poll parse-mode modifier")
					}
					r.PollParseMode = ParseMode(normalized)
				case "disable_notification":
					if r.PollDisableNotification != nil {
						return r, fmt.Errorf("duplicate or conflicting poll notification modifier")
					}
					disabled := normalized == "true"
					r.PollDisableNotification = &disabled
				}
			}
			r.Text = q
			r.Args = append([]any{q, opts}, positional...)
			r.SchemaParameters = append([]string(nil), shortestGeneratedParameters["sendPoll"]...)
			r.SchemaRequired = append([]string(nil), shortestGeneratedRequired["sendPoll"]...)
			return r, nil
		}
		if r.Pattern == "/album" {
			tail := strings.TrimSpace(rest)
			if !strings.HasPrefix(tail, "[") || !strings.HasSuffix(tail, "]") {
				return r, fmt.Errorf("album entries must use [type:media, ...]")
			}
			parts, e := splitTop(tail[1:len(tail)-1], ',')
			if e != nil || len(parts) < 2 || len(parts) > 10 {
				return r, fmt.Errorf("album requires 2–10 entries")
			}
			items := make([]MediaItem, 0, len(parts))
			for _, part := range parts {
				a, e := parseTypedMedia(part)
				if e != nil {
					return r, e
				}
				if len(a.Args) < 1 {
					return r, fmt.Errorf("empty album media")
				}
				media := fmt.Sprint(a.Args[0])
				caption := ""
				if len(a.Args) > 1 {
					caption = fmt.Sprint(a.Args[1])
				}
				kind := map[string]string{"sendPhoto": "photo", "sendVideo": "video", "sendAudio": "audio", "sendDocument": "document"}[a.Method]
				items = append(items, MediaItem{Type: kind, Media: media, Caption: caption})
			}
			r.Args = []any{items}
			return r, nil
		}
		vals, e := shortestTokens(rest)
		if e != nil {
			return r, e
		}
		if max := shortestParameterCount(r.Method); max >= 0 && len(vals) > max {
			return r, fmt.Errorf("%s accepts at most %d positional value(s), got %d", r.Pattern, max, len(vals))
		}
		if isShortestMediaMethod(r.Method) {
			for len(vals) > 1 {
				parameter, normalized, ok := shortestMediaModifier(r.Method, fmt.Sprint(vals[len(vals)-1]))
				if !ok {
					break
				}
				if parameter == "parse_mode" {
					if r.Modifiers.ParseMode != "" {
						return r, fmt.Errorf("duplicate media parse-mode modifier")
					}
					r.Modifiers.ParseMode = ParseMode(normalized)
				} else {
					r.Modifiers.DisableNotification = normalized == "true"
				}
				vals = vals[:len(vals)-1]
			}
		}
		if min := shortestRequiredArgs(r.Method); len(vals) < min {
			return r, fmt.Errorf("%s requires at least %d positional value(s), got %d", r.Pattern, min, len(vals))
		}
		r.Args = vals
		if r.Method == "sendMessage" && len(vals) > 0 {
			r.Text, _ = vals[0].(string)
			for _, v := range vals[1:] {
				if e := applyModifier(&r.Modifiers, fmt.Sprint(v)); e != nil {
					return r, e
				}
			}
		}
		if r.Method == "sendPhoto" || r.Method == "sendDocument" {
			if len(vals) > 2 {
				return r, fmt.Errorf("too many media arguments")
			}
			if len(vals) == 2 {
				if looksLikeMedia(fmt.Sprint(vals[0])) && !looksLikeMedia(fmt.Sprint(vals[1])) {
					return r, fmt.Errorf("media-first/caption-second order is not canonical")
				}
				if _, ok := vals[0].(string); !ok {
					return r, fmt.Errorf("caption must be quoted")
				}
			}
		}
		return r, nil
	}
	return r, fmt.Errorf("expected quoted reply, canonical API route, or language block target")
}

func shortestRequiredArgs(method string) int {
	switch method {
	case "sendMessage", "sendPhoto", "sendDocument", "sendVideo", "sendAudio", "setWebhook", "banChatMember":
		return 1
	case "sendLocation", "sendPoll", "editMessageText":
		return 2
	}
	fields, ok := shortestGeneratedParameters[method]
	if !ok {
		return 0
	}
	fields = shortestPositionalFields(fields)
	last := -1
	for _, required := range shortestGeneratedRequired[method] {
		for i, field := range fields {
			if field == required {
				// chat_id is filled from the matching update when omitted. Other
				// required fields retain their generated positional slot, including
				// any preceding optional fields that must be written as nil.
				if required != "chat_id" && i > last {
					last = i
				}
				break
			}
		}
	}
	return last + 1
}

func shortestParameterCount(method string) int {
	fields, ok := shortestGeneratedParameters[method]
	if !ok {
		return -1
	}
	return len(shortestPositionalFields(fields))
}

func shortestPositionalFields(fields []string) []string {
	if len(fields) <= 1 {
		return fields
	}
	for _, field := range fields {
		if field == "chat_id" {
			positional := make([]string, 0, len(fields)-1)
			for _, candidate := range fields {
				if candidate != "chat_id" {
					positional = append(positional, candidate)
				}
			}
			return positional
		}
	}
	return fields
}

func isShortestMediaMethod(method string) bool {
	return method == "sendPhoto" || method == "sendDocument" || method == "sendVideo" || method == "sendAudio"
}

func shortestMediaModifier(method, value string) (string, string, bool) {
	parameter, normalized := "", ""
	switch strings.ToLower(value) {
	case "html":
		parameter, normalized = "parse_mode", "HTML"
	case "markdown":
		parameter, normalized = "parse_mode", "Markdown"
	case "markdownv2":
		parameter, normalized = "parse_mode", "MarkdownV2"
	case "mute", "silent", "quiet":
		parameter, normalized = "disable_notification", "true"
	case "unmute", "notify":
		parameter, normalized = "disable_notification", "false"
	default:
		return "", "", false
	}
	return parameter, normalized, shortestHasParameter(method, parameter)
}

func shortestPollModifier(value string) (string, string, bool) {
	switch strings.ToLower(value) {
	case "html":
		return "question_parse_mode", "HTML", shortestHasParameter("sendPoll", "question_parse_mode")
	case "markdown":
		return "question_parse_mode", "Markdown", shortestHasParameter("sendPoll", "question_parse_mode")
	case "markdownv2":
		return "question_parse_mode", "MarkdownV2", shortestHasParameter("sendPoll", "question_parse_mode")
	case "mute", "silent", "quiet":
		return "disable_notification", "true", shortestHasParameter("sendPoll", "disable_notification")
	case "unmute", "notify":
		return "disable_notification", "false", shortestHasParameter("sendPoll", "disable_notification")
	default:
		return "", "", false
	}
}

func shortestHasParameter(method, parameter string) bool {
	for _, name := range shortestGeneratedParameters[method] {
		if name == parameter {
			return true
		}
	}
	return false
}

func shortestPollParams(route ShortestRoute, chat int64, question string, options []string) (map[string]any, error) {
	params := map[string]any{"chat_id": chat, "question": question, "options": options, "is_anonymous": true}
	if route.PollParseMode != "" {
		params["question_parse_mode"] = string(route.PollParseMode)
	}
	if route.PollDisableNotification != nil {
		params["disable_notification"] = *route.PollDisableNotification
	}
	fields := route.SchemaParameters
	if len(fields) == 0 {
		fields = shortestGeneratedParameters["sendPoll"]
	}
	for _, value := range route.Args[2:] {
		name := ""
		for _, candidate := range fields {
			if candidate != "chat_id" {
				if _, alreadySet := params[candidate]; !alreadySet {
					name = candidate
					break
				}
			}
		}
		if name == "" {
			return nil, fmt.Errorf("sendPoll positional arguments exceed known schema parameters")
		}
		params[name] = value
	}
	return params, nil
}

func parseBlockTarget(s string) (string, string, bool) {
	p := strings.Split(strings.TrimSpace(s), ":")
	if len(p) != 2 {
		return "", "", false
	}
	return p[0], p[1], p[0] == shortestHostLanguage && p[1] != "" && !strings.ContainsAny(p[1], " \t")
}
func isBlockTarget(s string) bool { _, _, ok := parseBlockTarget(s); return ok }
func foreignBlockTarget(s string) (string, bool) {
	p := strings.Split(strings.TrimSpace(s), ":")
	if len(p) == 2 && shortestForeignLanguages[p[0]] && p[1] != "" && !strings.ContainsAny(p[1], " \t") {
		return p[0], true
	}
	return "", false
}
func shortestMethod(route string) string {
	if method, ok := shortestGeneratedMethods[route]; ok {
		return method
	}
	switch route {
	case "/send":
		return "sendMessage"
	case "/photo":
		return "sendPhoto"
	case "/document":
		return "sendDocument"
	case "/location":
		return "sendLocation"
	case "/edit":
		return "editMessageText"
	case "/poll":
		return "sendPoll"
	case "/album":
		return "sendMediaGroup"
	case "/reply":
		return "sendMessage"
	case "/forward":
		return "forwardMessage"
	case "/copy":
		return "copyMessage"
	case "/updates":
		return "getUpdates"
	case "/webhook":
		return "setWebhook"
	case "/off":
		return "deleteWebhook"
	case "/ban":
		return "banChatMember"
	case "/count":
		return "getChatMemberCount"
	case "/callback_query":
		return "answerCallbackQuery"
	case "/inline_query":
		return "answerInlineQuery"
	}
	slug := strings.TrimPrefix(route, "/")
	if strings.HasPrefix(slug, "get-") || strings.HasPrefix(slug, "set-") || strings.HasPrefix(slug, "send-") || strings.HasPrefix(slug, "create-") || strings.HasPrefix(slug, "delete-") || strings.HasPrefix(slug, "edit-") || strings.HasPrefix(slug, "approve-") || strings.HasPrefix(slug, "decline-") || strings.HasPrefix(slug, "remove-") || strings.HasPrefix(slug, "revoke-") || strings.HasPrefix(slug, "close-") || strings.HasPrefix(slug, "open-") || strings.HasPrefix(slug, "stop-") || strings.HasPrefix(slug, "unban-") || strings.HasPrefix(slug, "pin-") || strings.HasPrefix(slug, "unpin-") || strings.HasPrefix(slug, "hide-") || strings.HasPrefix(slug, "unhide-") || strings.HasPrefix(slug, "promote-") || strings.HasPrefix(slug, "restrict-") || strings.HasPrefix(slug, "reopen-") || strings.HasPrefix(slug, "replace-") || strings.HasPrefix(slug, "repost-") || strings.HasPrefix(slug, "transfer-") || strings.HasPrefix(slug, "upgrade-") || strings.HasPrefix(slug, "verify-") {
		return kebabToCamel(slug)
	}
	for _, prefix := range []string{"get", "set", "send", "answer", "create", "delete", "edit", "approve", "decline", "remove", "revoke", "close", "open", "stop", "unban", "pin", "unpin", "hide", "unhide", "promote", "restrict", "reopen", "replace", "repost", "transfer", "upgrade", "verify", "forward", "copy", "export", "leave", "gift", "post", "save", "upload", "add", "refund", "convert", "read", "log"} {
		if prefix+strings.ReplaceAll(kebabToCamel(slug), "-", "") == "" {
			continue
		}
		if strings.HasPrefix(slug, "chat-") || strings.HasPrefix(slug, "my-") || strings.HasPrefix(slug, "business-") || strings.HasPrefix(slug, "forum-topic-") || strings.HasPrefix(slug, "sticker-") || strings.HasPrefix(slug, "message-") || strings.HasPrefix(slug, "user-") || strings.HasPrefix(slug, "managed-bot-") || strings.HasPrefix(slug, "general-forum-topic-") {
			return prefix + kebabToCamel(slug)
		}
	}
	return kebabToCamel(slug)
}
func kebabToCamel(s string) string {
	parts := strings.Split(s, "-")
	if len(parts) == 0 {
		return ""
	}
	out := parts[0]
	for _, v := range parts[1:] {
		if v != "" {
			out += strings.ToUpper(v[:1]) + v[1:]
		}
	}
	return out
}
func looksLikeMedia(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.Contains(s, "/") || strings.Contains(s, ".") || strings.HasPrefix(s, "BAAC")
}
func shortestTokens(s string) ([]any, error) {
	parts, e := splitShortestArgs(s)
	if e != nil {
		return nil, e
	}
	out := make([]any, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if named, _, ok := strings.Cut(part, "="); ok && isIdentifier(named) {
			return nil, fmt.Errorf("named API arguments are not canonical; use positional values")
		}
		if i := strings.IndexByte(part, '('); i > 0 && strings.HasSuffix(part, ")") && isIdentifier(strings.TrimSpace(part[:i])) {
			return nil, fmt.Errorf("API method-call wrappers are not canonical; use the method-free route")
		}
		v, e := parseShortestValue(part)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}
func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
func splitShortestArgs(s string) ([]string, error) {
	var out []string
	start := 0
	stack := []rune{}
	q, esc := false, false
	last := 0
	for i, r := range s {
		if esc {
			esc = false
			continue
		}
		if q {
			if r == '\\' {
				esc = true
			} else if r == '"' {
				q = false
			}
			continue
		}
		if r == '"' {
			q = true
			continue
		}
		switch r {
		case '[', '{', '(':
			stack = append(stack, r)
		case ']', ')', '}':
			if len(stack) == 0 || !shortestDelimiterMatches(stack[len(stack)-1], r) {
				return nil, fmt.Errorf("unbalanced value delimiters")
			}
			stack = stack[:len(stack)-1]
		case ',', ' ', '\t', '\n':
			if len(stack) == 0 {
				if strings.TrimSpace(s[start:i]) != "" {
					out = append(out, strings.TrimSpace(s[start:i]))
				}
				start = i + 1
				last = start
			}
		}
		_ = last
	}
	if q || len(stack) > 0 {
		return nil, fmt.Errorf("unterminated quoted string or unbalanced JSON value")
	}
	if strings.TrimSpace(s[start:]) != "" {
		out = append(out, strings.TrimSpace(s[start:]))
	}
	return out, nil
}

func shortestDelimiterMatches(open, close rune) bool {
	return open == '[' && close == ']' || open == '{' && close == '}' || open == '(' && close == ')'
}

func unquoteShortest(raw string) (string, error) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", fmt.Errorf("malformed quoted string")
	}
	var b strings.Builder
	b.WriteByte('"')
	escaped := false
	for _, r := range raw[1 : len(raw)-1] {
		if escaped {
			b.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			b.WriteRune(r)
			escaped = true
			continue
		}
		if r == '\n' {
			b.WriteString(`\n`)
			continue
		}
		if r == '\r' {
			b.WriteString(`\r`)
			continue
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return strconv.Unquote(b.String())
}
func parseShortestValue(s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty value")
	}
	if strings.HasPrefix(s, "\"") {
		v, e := unquoteShortest(s)
		if e != nil {
			return nil, fmt.Errorf("malformed quoted string: %w", e)
		}
		return v, nil
	}
	var v any
	if strings.HasPrefix(s, "[") || strings.HasPrefix(s, "{") {
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("malformed JSON value: %w", err)
		}
		return v, nil
	}
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	if n, e := strconv.ParseFloat(s, 64); e == nil {
		return n, nil
	}
	return s, nil
}
func parseQuotedHead(s string) (string, string, error) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '"' {
		return "", "", fmt.Errorf("expected quoted string")
	}
	esc := false
	for i := 1; i < len(s); i++ {
		if esc {
			esc = false
			continue
		}
		if s[i] == '\\' {
			esc = true
			continue
		}
		if s[i] == '"' {
			v, e := unquoteShortest(s[:i+1])
			if e != nil {
				return "", "", fmt.Errorf("malformed quoted string: %w", e)
			}
			return v, strings.TrimSpace(s[i+1:]), nil
		}
	}
	return "", "", fmt.Errorf("unterminated quoted string")
}
func parseShortModifiers(s string) (MessageOptions, error) {
	o := MessageOptions{}
	s = strings.TrimSpace(s)
	if s == "" {
		return o, nil
	}
	if strings.HasPrefix(s, "[") {
		close := shortestBracketEnd(s)
		if close > 0 {
			value := s[:close+1]
			var decoded any
			if err := json.Unmarshal([]byte(value), &decoded); err == nil {
				entities, ok := decoded.([]any)
				if !ok {
					return o, fmt.Errorf("JSON send array must contain message entities")
				}
				o.Entities = entities
				s = strings.TrimSpace(s[close+1:])
			} else {
				inner := strings.TrimSpace(s[1:close])
				buttons, e := parseKeyboard(inner)
				if e != nil {
					return o, e
				}
				o.ReplyMarkup = buttons
				s = strings.TrimSpace(s[close+1:])
			}
			if s == "" {
				return o, nil
			}
		}
	}
	vals, e := shortestTokens(s)
	if e != nil {
		return o, e
	}
	for _, v := range vals {
		if entities, ok := v.([]any); ok {
			if o.Entities != nil {
				return o, fmt.Errorf("duplicate message entities")
			}
			o.Entities = entities
			continue
		}
		if markup, ok := v.(map[string]any); ok {
			if o.ReplyMarkup != nil {
				return o, fmt.Errorf("duplicate reply markup")
			}
			o.ReplyMarkup = markup
			continue
		}
		if err := applyModifier(&o, fmt.Sprint(v)); err != nil {
			return o, err
		}
	}
	return o, nil
}

// shortestBracketEnd returns the byte offset of the closing bracket for a
// keyboard shorthand at the start of s. Quoted button text may contain a
// bracket, so the scan honors quoted strings.
func shortestBracketEnd(s string) int {
	quoted, escaped := false, false
	for i := 1; i < len(s); i++ {
		switch {
		case escaped:
			escaped = false
		case quoted && s[i] == '\\':
			escaped = true
		case quoted && s[i] == '"':
			quoted = false
		case !quoted && s[i] == '"':
			quoted = true
		case !quoted && s[i] == ']':
			return i
		}
	}
	return -1
}
func applyModifier(o *MessageOptions, s string) error {
	switch strings.ToLower(s) {
	case "html":
		if o.ParseMode != "" {
			return fmt.Errorf("duplicate parse-mode modifier")
		}
		o.ParseMode = HTML
	case "markdown":
		if o.ParseMode != "" {
			return fmt.Errorf("duplicate parse-mode modifier")
		}
		o.ParseMode = Markdown
	case "markdownv2":
		if o.ParseMode != "" {
			return fmt.Errorf("duplicate parse-mode modifier")
		}
		o.ParseMode = MarkdownV2
	case "mute", "silent", "quiet":
		o.DisableNotification = true
	case "unmute", "notify":
		o.DisableNotification = false
	case "pin":
		o.Pin = true
	default:
		return fmt.Errorf("unknown message modifier %q", s)
	}
	return nil
}
func parseKeyboard(s string) (any, error) {
	parts, e := splitTop(s, ',')
	if e != nil {
		return nil, e
	}
	buttons := make([]InlineButton, 0, len(parts))
	for _, p := range parts {
		i := unquotedRuneIndex(p, ':')
		if i < 0 {
			return nil, fmt.Errorf("keyboard entry must be label:callback")
		}
		a, e := parseButtonPart(p[:i])
		if e != nil {
			return nil, e
		}
		b, e := parseButtonPart(p[i+1:])
		if e != nil {
			return nil, e
		}
		buttons = append(buttons, Button(a, b))
	}
	if len(buttons) == 0 {
		return nil, fmt.Errorf("keyboard cannot be empty")
	}
	return Keyboard(buttons...), nil
}

func unquotedRuneIndex(s string, delimiter rune) int {
	quoted, escaped := false, false
	for i, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if quoted && r == '\\' {
			escaped = true
			continue
		}
		if r == '"' {
			quoted = !quoted
			continue
		}
		if !quoted && r == delimiter {
			return i
		}
	}
	return -1
}

func parseButtonPart(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "\"") {
		v, e := strconv.Unquote(s)
		return v, e
	}
	if s == "" || strings.ContainsAny(s, " \t") {
		return "", fmt.Errorf("keyboard label/callback with spaces must be quoted")
	}
	return s, nil
}
func splitTop(s string, sep rune) ([]string, error) {
	var out []string
	start := 0
	stack := []rune{}
	q, esc := false, false
	for i, r := range s {
		if esc {
			esc = false
			continue
		}
		if q {
			if r == '\\' {
				esc = true
			} else if r == '"' {
				q = false
			}
			continue
		}
		if r == '"' {
			q = true
			continue
		}
		switch r {
		case '[', '{', '(':
			stack = append(stack, r)
		case ']', ')', '}':
			if len(stack) == 0 || !shortestDelimiterMatches(stack[len(stack)-1], r) {
				return nil, fmt.Errorf("unbalanced value")
			}
			stack = stack[:len(stack)-1]
		default:
			if r == sep && len(stack) == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + len(string(r))
			}
		}
	}
	if q || len(stack) > 0 {
		return nil, fmt.Errorf("unterminated string or unbalanced value")
	}
	out = append(out, strings.TrimSpace(s[start:]))
	return out, nil
}
func parseTypedMedia(s string) (ShortestAction, error) {
	parts, e := splitShortestArgs(s)
	if e != nil || len(parts) < 1 {
		return ShortestAction{}, fmt.Errorf("invalid typed media sequence entry")
	}
	head := parts[0]
	i := strings.Index(head, ":")
	if i < 0 {
		return ShortestAction{}, fmt.Errorf("media sequence entries must use type:media")
	}
	kind, media := head[:i], head[i+1:]
	methods := map[string]string{"photo": "sendPhoto", "video": "sendVideo", "audio": "sendAudio", "document": "sendDocument"}
	method := methods[kind]
	if method == "" || media == "" {
		return ShortestAction{}, fmt.Errorf("unsupported or empty typed media entry")
	}
	mv, e := parseShortestValue(media)
	if e != nil {
		return ShortestAction{}, e
	}
	vals := []any{mv}
	if len(parts) > 1 {
		caption, e := parseShortestValue(parts[1])
		if e != nil {
			return ShortestAction{}, e
		}
		vals = append(vals, caption)
	}
	if len(parts) > 2 {
		for _, x := range parts[2:] {
			v, e := parseShortestValue(x)
			if e != nil {
				return ShortestAction{}, e
			}
			vals = append(vals, v)
		}
	}
	return ShortestAction{Method: method, Args: vals}, nil
}

// NewShortestBot parses and installs a block-free shortest-syntax program on
// the native ll-go daemon runtime.
func NewShortestBot(cfg Config, source string) (*Bot, error) {
	return newShortestBot(cfg, source, nil)
}

// newShortestBot accepts a client only for deterministic schema-fetch testing;
// the public standalone constructor uses the default HTTP client.
func newShortestBot(cfg Config, source string, client *http.Client) (*Bot, error) {
	doc, err := schema.Fetch(context.Background(), client)
	if err != nil {
		return nil, err
	}
	return NewShortestBotWithSchema(cfg, source, doc)
}

// NewShortestBotWithSchema creates a shortest-syntax bot using an explicitly
// supplied schema. It performs no network access.
func NewShortestBotWithSchema(cfg Config, source string, doc *schema.Document) (*Bot, error) {
	program, err := ParseShortestSyntaxWithSchema(source, doc)
	if err != nil {
		return nil, err
	}
	bot, err := New(cfg, func(ctx context.Context, u Update, b *Bot) error {
		for _, route := range program.Routes {
			if !shortestRouteMatches(route, u) {
				continue
			}
			if route.Method == "" {
				if route.Text != "" {
					chat := shortestChatID(u)
					if chat == 0 {
						return fmt.Errorf("line %d: inline reply requires a message with chat_id", route.Line)
					}
					text, e := Expand(route.Text, u)
					if e != nil {
						return e
					}
					opts := route.Modifiers
					opts.ReplyMarkup = route.Keyboard
					if u.Message != nil && u.Message.MessageID != 0 {
						opts.ReplyToMessageID = u.Message.MessageID
					}
					if e = b.SendText(ctx, chat, text, opts); e != nil {
						return e
					}
				}
				return nil
			}
			if len(route.Sequence) > 0 {
				for _, a := range route.Sequence {
					if e := runShortestAction(ctx, b, u, route, a.Method, a.Args); e != nil {
						return e
					}
				}
				return nil
			}
			return runShortestAction(ctx, b, u, route, route.Method, route.Args)
		}
		return nil
	})
	return bot, err
}

func shortestRouteMatches(r ShortestRoute, u Update) bool {
	if r.Pattern == "text" {
		text := shortestMessageText(u)
		return text != "" && !strings.HasPrefix(text, "/")
	}
	if strings.HasPrefix(r.Pattern, "/") {
		return shortestMessageText(u) == r.Pattern
	}
	if !eventPresent(r.Pattern, u) {
		return false
	}
	if r.Payload == "" {
		return true
	}
	data, e := json.Marshal(u)
	if e != nil {
		return false
	}
	return shortestEventHasPayload(data, r.Pattern, r.Payload)
}

func shortestMessageText(u Update) string {
	if u.Message != nil {
		return u.Message.Text
	}
	for _, event := range []string{"edited_message", "channel_post", "edited_channel_post", "business_message", "edited_business_message"} {
		raw, ok := u.EventPayloads[event]
		if !ok {
			continue
		}
		var message struct {
			Text    string `json:"text"`
			Caption string `json:"caption"`
		}
		if json.Unmarshal(raw, &message) == nil {
			if message.Text != "" {
				return message.Text
			}
			return message.Caption
		}
	}
	return ""
}

// shortestEventHasPayload searches only the selected event object and its
// known identity objects. Searching PayloadFields for the whole update can
// accidentally match an unrelated event carried alongside this event.
func shortestEventHasPayload(update []byte, event, wanted string) bool {
	var root map[string]json.RawMessage
	if json.Unmarshal(update, &root) != nil {
		return false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(root[event], &object) != nil {
		return false
	}
	for _, key := range []string{"data", "query", "id", "user_id", "chat_id", "invoice_payload"} {
		if scalarField(object[key]) == wanted {
			return true
		}
	}
	for _, key := range []string{"from", "user", "chat"} {
		var nested map[string]json.RawMessage
		if json.Unmarshal(object[key], &nested) != nil {
			continue
		}
		for _, field := range []string{"id", "user_id", "chat_id"} {
			if scalarField(nested[field]) == wanted {
				return true
			}
		}
	}
	return false
}
func shortestChatID(u Update) int64 {
	if u.Message != nil {
		return u.Message.Chat.ID
	}
	if u.CallbackQuery != nil && u.CallbackQuery.Message != nil {
		return u.CallbackQuery.Message.Chat.ID
	}
	b, e := json.Marshal(u)
	if e != nil {
		return 0
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil {
		return 0
	}
	for _, raw := range root {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			continue
		}
		if v := rawInt64(obj["chat_id"]); v != 0 {
			return v
		}
		var chat map[string]json.RawMessage
		if json.Unmarshal(obj["chat"], &chat) == nil {
			if v := rawInt64(chat["id"]); v != 0 {
				return v
			}
		}
	}
	return 0
}
func rawInt64(v json.RawMessage) int64 {
	var n int64
	if json.Unmarshal(v, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		n, _ = strconv.ParseInt(s, 10, 64)
	}
	return n
}

func runShortestAction(ctx context.Context, b *Bot, u Update, r ShortestRoute, method string, args []any) error {
	chat := shortestChatID(u)
	vals := make([]any, len(args))
	for i, v := range args {
		x, e := expandShortestValue(v, u)
		if e != nil {
			return fmt.Errorf("line %d: %w", r.Line, e)
		}
		vals[i] = x
	}
	params := map[string]any{}
	switch method {
	case "answerCallbackQuery":
		if u.CallbackQuery == nil {
			return fmt.Errorf("line %d: callback_query response requires callback context", r.Line)
		}
		params["callback_query_id"] = u.CallbackQuery.ID
		if len(vals) > 0 {
			params["text"] = vals[0]
		}
		params["show_alert"] = r.Alert
	case "answerInlineQuery":
		if u.InlineQuery == nil {
			return fmt.Errorf("line %d: inline_query response requires inline-query context", r.Line)
		}
		params["inline_query_id"] = u.InlineQuery.ID
		if len(vals) > 0 {
			params["results"] = vals[0]
		}
	case "sendMessage":
		if len(vals) == 0 {
			return fmt.Errorf("line %d: sendMessage requires text", r.Line)
		}
		if chat == 0 {
			return fmt.Errorf("line %d: sendMessage needs an update chat", r.Line)
		}
		text := fmt.Sprint(vals[0])
		opts := r.Modifiers
		opts.ReplyMarkup = r.Modifiers.ReplyMarkup
		if routeIsReply(r) {
			if u.Message == nil || u.Message.MessageID == 0 {
				return fmt.Errorf("line %d: inline reply requires an incoming message", r.Line)
			}
			opts.ReplyToMessageID = u.Message.MessageID
		}
		return b.SendText(ctx, chat, text, opts)
	case "sendPhoto", "sendDocument", "sendVideo", "sendAudio":
		if chat == 0 {
			return fmt.Errorf("line %d: media action needs an update chat", r.Line)
		}
		caption, media := "", ""
		if len(vals) == 1 {
			media = fmt.Sprint(vals[0])
		} else if len(vals) >= 2 {
			if len(r.Sequence) > 0 {
				media, caption = fmt.Sprint(vals[0]), fmt.Sprint(vals[1])
			} else {
				caption, media = fmt.Sprint(vals[0]), fmt.Sprint(vals[1])
			}
		}
		if len(vals) > 2 {
			return fmt.Errorf("line %d: too many media arguments", r.Line)
		}
		mediaArgs := MediaArgs{ChatID: chat, Caption: caption, Media: media,
			DisableNotification: r.Modifiers.DisableNotification,
			ParseMode:           r.Modifiers.ParseMode, ReplyMarkup: r.Modifiers.ReplyMarkup}
		switch method {
		case "sendPhoto":
			return b.SendPhoto(ctx, mediaArgs)
		case "sendDocument":
			return b.SendDocument(ctx, mediaArgs)
		case "sendVideo":
			return b.SendVideo(ctx, mediaArgs)
		default:
			return b.SendAudio(ctx, mediaArgs)
		}
	case "sendLocation":
		if len(vals) < 2 {
			return fmt.Errorf("line %d: location requires latitude and longitude", r.Line)
		}
		lat, e := numberFloat(vals[0])
		if !e {
			return fmt.Errorf("line %d: invalid latitude", r.Line)
		}
		lon, e := numberFloat(vals[1])
		if !e {
			return fmt.Errorf("line %d: invalid longitude", r.Line)
		}
		return b.Location(ctx, chat, lat, lon, r.Modifiers)
	case "sendPoll":
		if chat == 0 {
			return fmt.Errorf("line %d: poll needs an update chat", r.Line)
		}
		if len(vals) < 2 {
			return fmt.Errorf("line %d: poll requires question and options", r.Line)
		}
		opts, ok := vals[1].([]string)
		if !ok {
			if raw, yes := vals[1].([]any); yes {
				opts = make([]string, len(raw))
				for i, x := range raw {
					opts[i] = fmt.Sprint(x)
				}
			} else {
				return fmt.Errorf("line %d: poll options must be an array", r.Line)
			}
		}
		params, err := shortestPollParams(r, chat, fmt.Sprint(vals[0]), opts)
		if err != nil {
			return fmt.Errorf("line %d: %w", r.Line, err)
		}
		return b.API(ctx, "sendPoll", params, nil)
	case "sendMediaGroup":
		if chat == 0 {
			return fmt.Errorf("line %d: album requires update chat context", r.Line)
		}
		if len(vals) == 0 {
			return fmt.Errorf("line %d: album media is required", r.Line)
		}
		items, ok := vals[0].([]MediaItem)
		if !ok {
			return fmt.Errorf("line %d: invalid album entries", r.Line)
		}
		return b.Album(ctx, chat, items...)
	case "forwardMessage", "copyMessage":
		if chat == 0 {
			return fmt.Errorf("line %d: action requires message/chat context", r.Line)
		}
		if len(vals) > 0 {
			return fmt.Errorf("line %d: forward/copy currently use the triggering message only", r.Line)
		}
		if method == "forwardMessage" {
			return b.ForwardCurrent(ctx, u, 0)
		}
		return b.CopyCurrent(ctx, u, 0)
	case "getChatMemberCount":
		if len(vals) > 1 {
			return fmt.Errorf("line %d: count accepts at most one chat identifier", r.Line)
		}
		target := any(chat)
		if len(vals) == 1 {
			target = vals[0]
		}
		if target == int64(0) || target == nil || target == "" {
			return fmt.Errorf("line %d: count requires a chat identifier or current chat context", r.Line)
		}
		return b.API(ctx, "getChatMemberCount", map[string]any{"chat_id": target}, nil)
	case "deleteWebhook":
		return b.Off(ctx, false)
	case "setWebhook":
		if len(vals) == 0 {
			return fmt.Errorf("line %d: webhook requires a URL", r.Line)
		}
		return b.Webhook(ctx, fmt.Sprint(vals[0]))
	case "banChatMember":
		if len(vals) == 0 {
			return fmt.Errorf("line %d: ban requires user_id", r.Line)
		}
		uid, ok := numberInt(vals[0])
		if !ok {
			return fmt.Errorf("line %d: invalid user id", r.Line)
		}
		return b.Ban(ctx, chat, uid)
	case "editMessageText":
		if len(vals) < 2 {
			return fmt.Errorf("line %d: edit requires text and target identifier(s)", r.Line)
		}
		if len(vals) == 2 {
			target := fmt.Sprint(vals[1])
			if n, ok := numberInt(vals[1]); ok {
				return b.Edit(ctx, fmt.Sprint(vals[0]), chat, n, "", r.Modifiers.ParseMode)
			}
			return b.Edit(ctx, fmt.Sprint(vals[0]), 0, 0, target, r.Modifiers.ParseMode)
		}
		messageID, ok := numberInt(vals[2])
		if !ok {
			return fmt.Errorf("line %d: edit message identifier must be an integer ID", r.Line)
		}
		if chatID, ok := numberInt(vals[1]); ok {
			return b.Edit(ctx, fmt.Sprint(vals[0]), chatID, messageID, "", r.Modifiers.ParseMode)
		}
		chatID := fmt.Sprint(vals[1])
		if chatID == "" {
			return fmt.Errorf("line %d: edit chat identifier cannot be empty", r.Line)
		}
		params := map[string]any{"chat_id": chatID, "message_id": messageID, "text": fmt.Sprint(vals[0])}
		if r.Modifiers.ParseMode != "" {
			params["parse_mode"] = r.Modifiers.ParseMode
		}
		return b.API(ctx, "editMessageText", params, nil)
	case "getUpdates":
		_, e := b.Updates(ctx, 0, 0, 0)
		return e
	default:
		params, err := genericShortestParamsForRoute(method, vals, chat, u, r)
		if err != nil {
			return fmt.Errorf("line %d: %w", r.Line, err)
		}
		if err = ValidateMethodParams(method, params); err != nil {
			return fmt.Errorf("line %d: %w", r.Line, err)
		}
		return b.API(ctx, method, params, nil)
	}
	return b.API(ctx, method, params, nil)
}
func routeIsReply(r ShortestRoute) bool { return r.Pattern == "/reply" }
func expandShortestValue(v any, u Update) (any, error) {
	switch x := v.(type) {
	case string:
		return Expand(x, u)
	case []any:
		y := make([]any, len(x))
		for i, v := range x {
			z, e := expandShortestValue(v, u)
			if e != nil {
				return nil, e
			}
			y[i] = z
		}
		return y, nil
	case map[string]any:
		y := map[string]any{}
		for k, v := range x {
			z, e := expandShortestValue(v, u)
			if e != nil {
				return nil, e
			}
			y[k] = z
		}
		return y, nil
	default:
		return v, nil
	}
}
func genericShortestParams(method string, args []any, chat int64, u Update) (map[string]any, error) {
	return genericShortestParamsForRoute(method, args, chat, u, ShortestRoute{})
}
func genericShortestParamsForRoute(method string, args []any, chat int64, u Update, route ShortestRoute) (map[string]any, error) {
	fields, ok := route.SchemaParameters, len(route.SchemaParameters) > 0
	if !ok {
		fields, ok = shortestGeneratedParameters[method]
	}
	if !ok {
		return nil, fmt.Errorf("route resolves to %s but no checked-in positional schema is available", method)
	}
	positionalFields := shortestPositionalFields(fields)
	if len(args) > len(positionalFields) {
		return nil, fmt.Errorf("%s accepts at most %d positional values, got %d", method, len(positionalFields), len(args))
	}
	p := map[string]any{}
	for i, v := range args {
		if v != nil {
			p[positionalFields[i]] = v
		}
	}
	hasChatID := false
	for _, field := range fields {
		if field == "chat_id" {
			hasChatID = true
			break
		}
	}
	if chat != 0 && hasChatID {
		if _, exists := p["chat_id"]; !exists {
			p["chat_id"] = chat
		}
	}
	// Catalog routes may require identifiers carried by the triggering update
	// (for example message_id, user_id, or a query id). Infer only fields that
	// are both present in the generated schema and exposed by PayloadFields;
	// never guess a value for an unavailable field.
	if payload, err := json.Marshal(u); err == nil {
		if contextFields, err := PayloadFields(payload); err == nil {
			for _, field := range fields {
				if _, exists := p[field]; exists {
					continue
				}
				if value, available := contextFields[field]; available && value != "" {
					p[field] = value
				}
			}
		}
	}
	requiredFields := route.SchemaRequired
	if requiredFields == nil {
		requiredFields = shortestGeneratedRequired[method]
	}
	for _, required := range requiredFields {
		if value, exists := p[required]; !exists || value == nil || value == "" {
			return nil, fmt.Errorf("%s requires positional value for %s", method, required)
		}
	}
	return p, nil
}
