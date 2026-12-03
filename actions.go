package llgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ll-tg/ll-go/lib/schema"
)

// ParseMode selects Telegram's text parsing format.
type ParseMode string

const (
	HTML       ParseMode = "HTML"
	Markdown   ParseMode = "Markdown"
	MarkdownV2 ParseMode = "MarkdownV2"
	MARKDOWN             = Markdown
	MARKDOWNV2           = MarkdownV2
)

// Mute, Silent, and Quiet are notification-suppression aliases. Unmute and
// Notify explicitly restore ordinary notification behavior.
func Mute() MessageOptions   { return MessageOptions{DisableNotification: true} }
func Silent() MessageOptions { return Mute() }
func Quiet() MessageOptions  { return Mute() }
func Unmute() MessageOptions { return MessageOptions{} }
func Notify() MessageOptions { return Unmute() }

// MessageOptions models the common direct-message modifiers in the shortest syntax.
type MessageOptions struct {
	ParseMode           ParseMode
	DisableNotification bool
	ProtectContent      bool
	ReplyToMessageID    int64
	ReplyMarkup         any
	Entities            any
	Pin                 bool
}

func (o MessageOptions) params() map[string]any {
	p := map[string]any{}
	if o.ParseMode != "" {
		p["parse_mode"] = string(o.ParseMode)
	}
	if o.DisableNotification {
		p["disable_notification"] = true
	}
	if o.ProtectContent {
		p["protect_content"] = true
	}
	if o.ReplyToMessageID != 0 {
		p["reply_parameters"] = map[string]any{"message_id": o.ReplyToMessageID}
	}
	if o.ReplyMarkup != nil {
		p["reply_markup"] = o.ReplyMarkup
	}
	if o.Entities != nil {
		p["entities"] = o.Entities
	}
	return p
}
func (b *Bot) SendText(ctx context.Context, chatID int64, text string, opts MessageOptions) error {
	p := opts.params()
	p["chat_id"] = chatID
	p["text"] = text
	if opts.Pin {
		var msg struct {
			MessageID int64 `json:"message_id"`
		}
		if err := b.API(ctx, "sendMessage", p, &msg); err != nil {
			return err
		}
		return b.API(ctx, "pinChatMessage", map[string]any{"chat_id": chatID, "message_id": msg.MessageID, "disable_notification": opts.DisableNotification}, nil)
	}
	return b.API(ctx, "sendMessage", p, nil)
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

// Keyboard builds one inline-keyboard row from label-to-callback pairs.
func Keyboard(buttons ...InlineButton) InlineKeyboardMarkup {
	return InlineKeyboardMarkup{InlineKeyboard: [][]InlineButton{buttons}}
}
func Button(label, callback string) InlineButton {
	return InlineButton{Text: label, CallbackData: callback}
}

// MediaArgs accepts a media path/URL and caption in either order through named fields.
type MediaArgs struct {
	ChatID              int64
	Media, Caption      string
	DisableNotification bool
	ReplyToMessageID    int64
	ParseMode           ParseMode
	ReplyMarkup         any
}

func (b *Bot) SendPhoto(ctx context.Context, a MediaArgs) error {
	return b.sendMedia(ctx, "sendPhoto", a)
}
func (b *Bot) SendDocument(ctx context.Context, a MediaArgs) error {
	return b.sendMedia(ctx, "sendDocument", a)
}
func (b *Bot) SendVideo(ctx context.Context, a MediaArgs) error {
	return b.sendMedia(ctx, "sendVideo", a)
}
func (b *Bot) SendAudio(ctx context.Context, a MediaArgs) error {
	return b.sendMedia(ctx, "sendAudio", a)
}
func (b *Bot) sendMedia(ctx context.Context, method string, a MediaArgs) error {
	if a.Media == "" {
		return errors.New("media is required")
	}
	field := map[string]string{"sendPhoto": "photo", "sendDocument": "document", "sendVideo": "video", "sendAudio": "audio"}[method]
	if field == "" {
		return fmt.Errorf("unsupported media method %q", method)
	}
	p := map[string]any{"chat_id": a.ChatID, "caption": a.Caption, "disable_notification": a.DisableNotification}
	if a.ParseMode != "" {
		p["parse_mode"] = string(a.ParseMode)
	}
	if a.ReplyMarkup != nil {
		p["reply_markup"] = a.ReplyMarkup
	}
	if a.ReplyToMessageID != 0 {
		p["reply_parameters"] = map[string]any{"message_id": a.ReplyToMessageID}
	}
	if a.Media != "" {
		if strings.HasPrefix(a.Media, "http://") || strings.HasPrefix(a.Media, "https://") || !b.isLocalMediaPath(a.Media) {
			p[field] = a.Media
		} else {
			return b.uploadMedia(ctx, method, p, a.Media)
		}
	}
	return b.API(ctx, method, p, nil)
}

func (b *Bot) isLocalMediaPath(media string) bool {
	if filepath.IsAbs(media) || strings.ContainsAny(media, "/\\") || filepath.Ext(media) != "" {
		return true
	}
	if b != nil && strings.TrimSpace(b.config().FileRoot) != "" {
		_, err := b.resolveUploadPath(media)
		return err == nil
	}
	return false
}

// uploadMedia sends a local regular file with Telegram's multipart/form-data API.
func (b *Bot) uploadMedia(ctx context.Context, method string, params map[string]any, path string) error {
	if err := ValidateMethodParams(method, params); err != nil {
		return err
	}
	resolved, err := b.resolveUploadPath(path)
	if err != nil {
		return err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("media path must be a regular file")
	}
	if info.Size() > 16<<20 {
		return errors.New("media file exceeds 16 MiB limit")
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range params {
		if v != nil {
			encoded, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if err := w.WriteField(k, string(encoded)); err != nil {
				return err
			}
		}
	}
	field := map[string]string{"sendPhoto": "photo", "sendDocument": "document", "sendVideo": "video", "sendAudio": "audio"}[method]
	if field == "" {
		return fmt.Errorf("unsupported media upload method %q", method)
	}
	part, err := w.CreateFormFile(field, filepath.Base(path))
	if err != nil {
		return err
	}
	if n, copyErr := io.Copy(part, io.LimitReader(f, (16<<20)+1)); copyErr != nil {
		return copyErr
	} else if n > 16<<20 {
		return errors.New("media file exceeds 16 MiB limit")
	}
	if err = w.Close(); err != nil {
		return err
	}
	cfg := b.config()
	responseBody, statusCode, status, err := b.doTelegram(ctx, cfg, canonicalMethod(method), w.FormDataContentType(), body.Bytes())
	if err != nil {
		return err
	}
	var e apiEnvelope
	if err = json.Unmarshal(responseBody, &e); err != nil {
		if statusCode < 200 || statusCode >= 300 {
			return fmt.Errorf("telegram HTTP status %s", status)
		}
		return err
	}
	if !e.OK {
		return &APIError{Method: method, Description: e.Description, RetryAfter: time.Duration(e.Parameters.RetryAfter) * time.Second}
	}
	if statusCode < 200 || statusCode >= 300 {
		return fmt.Errorf("telegram HTTP status %s", status)
	}
	return nil
}

// resolveUploadPath confines source-relative media files to Config.FileRoot.
func (b *Bot) resolveUploadPath(path string) (string, error) {
	if b == nil || strings.TrimSpace(b.config().FileRoot) == "" {
		return "", errors.New("local media uploads require Config.FileRoot")
	}
	if filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", errors.New("media path must be relative to Config.FileRoot")
	}
	for _, component := range strings.Split(filepath.ToSlash(path), "/") {
		if component == ".." {
			return "", errors.New("media path traversal is not allowed")
		}
	}
	clean := filepath.Clean(path)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("media path escapes Config.FileRoot")
	}
	root, err := filepath.Abs(b.config().FileRoot)
	if err != nil {
		return "", fmt.Errorf("resolve media root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve media root: %w", err)
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root, clean))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("media path escapes Config.FileRoot")
	}
	return target, nil
}

// Call maps common Telegram methods' documented positional arguments to API fields.
func (b *Bot) Call(ctx context.Context, method string, args ...any) error {
	method = canonicalMethod(method)
	profiles := map[string][]string{"sendMessage": {"chat_id", "text"}, "sendPhoto": {"chat_id", "caption", "photo"}, "sendDocument": {"chat_id", "caption", "document"}, "sendLocation": {"chat_id", "latitude", "longitude"}, "sendPoll": {"chat_id", "question", "options"}, "editMessageText": {"chat_id", "message_id", "text"}, "forwardMessage": {"chat_id", "from_chat_id", "message_id"}, "copyMessage": {"chat_id", "from_chat_id", "message_id"}}
	fields, ok := profiles[method]
	if !ok {
		return fmt.Errorf("no positional profile for %s; use API", method)
	}
	if len(args) != len(fields) {
		return fmt.Errorf("%s expects %d positional arguments, got %d", method, len(fields), len(args))
	}
	p := make(map[string]any, len(args))
	for i, key := range fields {
		p[key] = args[i]
	}
	return b.API(ctx, method, p, nil)
}

// CallWithSchema supports positional invocation of every method in the current
// Telegram schema. A nil document fetches the authoritative upstream schema for
// this call; supplied documents are useful for offline/custom fixtures. Values
// follow parameter order; pass nil for an omitted optional position.
func (b *Bot) CallWithSchema(ctx context.Context, method string, doc *schema.Document, args ...any) error {
	if doc == nil {
		var err error
		doc, err = schema.Fetch(ctx, nil)
		if err != nil {
			return err
		}
	}
	canonical := canonicalMethod(method)
	var found *schema.Method
	for i := range doc.Methods {
		if canonicalMethod(doc.Methods[i].Name) == canonical {
			found = &doc.Methods[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("unknown Telegram method %q", method)
	}
	if len(args) > len(found.Parameters) {
		return fmt.Errorf("%s accepts at most %d positional parameters, got %d", method, len(found.Parameters), len(args))
	}
	params := make(map[string]any, len(args))
	for i, value := range args {
		if value != nil {
			params[found.Parameters[i].Name] = value
		}
	}
	if err := ValidateParameters(method, params, doc); err != nil {
		return err
	}
	return b.API(ctx, method, params, nil)
}

func (b *Bot) SendLocation(ctx context.Context, chatID int64, latitude, longitude float64, opts MessageOptions) error {
	if latitude < -90 || latitude > 90 || longitude < -180 || longitude > 180 {
		return errors.New("invalid latitude or longitude")
	}
	p := opts.params()
	p["chat_id"] = chatID
	p["latitude"] = latitude
	p["longitude"] = longitude
	return b.API(ctx, "sendLocation", p, nil)
}

// EditMessageText uses explicit chat and message IDs, avoiding ambiguous positional inference.
func (b *Bot) EditMessageText(ctx context.Context, chatID, messageID int64, text string, mode ParseMode) error {
	p := map[string]any{"chat_id": chatID, "message_id": messageID, "text": text}
	if mode != "" {
		p["parse_mode"] = mode
	}
	return b.API(ctx, "editMessageText", p, nil)
}
func (b *Bot) SendPoll(ctx context.Context, chatID int64, question string, options []string, anonymous bool) error {
	if strings.TrimSpace(question) == "" {
		return errors.New("poll question is required")
	}
	if len(options) < 2 || len(options) > 10 {
		return errors.New("poll requires between 2 and 10 options")
	}
	for _, x := range options {
		if strings.TrimSpace(x) == "" {
			return errors.New("poll options cannot be empty")
		}
	}
	return b.API(ctx, "sendPoll", map[string]any{"chat_id": chatID, "question": question, "options": options, "is_anonymous": anonymous}, nil)
}
func (b *Bot) ReplyTo(ctx context.Context, u Update, text string, opts MessageOptions) error {
	if u.Message == nil || u.Message.MessageID == 0 {
		return errors.New("reply requires an update message")
	}
	opts.ReplyToMessageID = u.Message.MessageID
	return b.SendText(ctx, u.Message.Chat.ID, text, opts)
}

// ReplyCurrent is the concise canonical reply shortcut. Reply remains the
// compatibility-preserving direct send to the current chat.
func (b *Bot) ReplyCurrent(ctx context.Context, u Update, text string) error {
	return b.ReplyTo(ctx, u, text, MessageOptions{})
}

// Send is the compact typed spelling for a direct text action.
func (b *Bot) Send(ctx context.Context, chatID int64, text string, opts MessageOptions) error {
	return b.SendText(ctx, chatID, text, opts)
}

// Photo follows shortest-syntax positional order: caption, then media.
func (b *Bot) Photo(ctx context.Context, chatID int64, caption, media string) error {
	return b.SendPhoto(ctx, MediaArgs{ChatID: chatID, Caption: caption, Media: media})
}

// Document follows shortest-syntax positional order: caption, then media.
func (b *Bot) Document(ctx context.Context, chatID int64, caption, media string) error {
	return b.SendDocument(ctx, MediaArgs{ChatID: chatID, Caption: caption, Media: media})
}

// Video and Audio use Telegram's media-then-caption parameter shape while
// retaining the same safe local-upload handling as photo and document.
func (b *Bot) Video(ctx context.Context, chatID int64, media, caption string) error {
	return b.SendVideo(ctx, MediaArgs{ChatID: chatID, Caption: caption, Media: media})
}
func (b *Bot) Audio(ctx context.Context, chatID int64, media, caption string) error {
	return b.SendAudio(ctx, MediaArgs{ChatID: chatID, Caption: caption, Media: media})
}

// Location preserves canonical latitude-before-longitude positional order.
func (b *Bot) Location(ctx context.Context, chatID int64, latitude, longitude float64, opts MessageOptions) error {
	return b.SendLocation(ctx, chatID, latitude, longitude, opts)
}

// Poll sends a poll using the compact shortest-syntax action name.
func (b *Bot) Poll(ctx context.Context, chatID int64, question string, options []string, anonymous bool) error {
	return b.SendPoll(ctx, chatID, question, options, anonymous)
}

// Edit uses updated text followed by chat and message identifiers. Pass an
// empty chat ID and put the opaque inline identifier in inlineMessageID instead.
func (b *Bot) Edit(ctx context.Context, text string, chatID, messageID int64, inlineMessageID string, mode ParseMode) error {
	p := map[string]any{"text": text}
	if inlineMessageID != "" {
		p["inline_message_id"] = inlineMessageID
	} else {
		if chatID > 0 && messageID < 0 {
			chatID, messageID = messageID, chatID
		}
		if chatID > 0 && messageID > 0 && messageID > chatID {
			chatID, messageID = messageID, chatID
		}
		p["chat_id"], p["message_id"] = chatID, messageID
	}
	if mode != "" {
		p["parse_mode"] = mode
	}
	return b.API(ctx, "editMessageText", p, nil)
}

// Album sends 2–10 photo/video entries, or a homogeneous audio/document group.
// Telegram file IDs and HTTP(S) URLs are supported. Relative local paths are
// uploaded as multipart attachments under Config.FileRoot.
func (b *Bot) Album(ctx context.Context, chatID int64, items ...MediaItem) error {
	if len(items) < 2 || len(items) > 10 {
		return errors.New("album requires between 2 and 10 media items")
	}
	media := make([]map[string]any, 0, len(items))
	local := make(map[string]string)
	for i, item := range items {
		if !oneOf(item.Type, "photo", "video", "audio", "document") || strings.TrimSpace(item.Media) == "" {
			return fmt.Errorf("album items require photo/video/audio/document type and a media value")
		}
		mediaRef := item.Media
		if !strings.HasPrefix(mediaRef, "http://") && !strings.HasPrefix(mediaRef, "https://") && b.isLocalMediaPath(mediaRef) {
			field := fmt.Sprintf("album_file_%d", i)
			if _, err := b.resolveUploadPath(mediaRef); err != nil {
				return err
			}
			local[field] = mediaRef
			mediaRef = "attach://" + field
		}
		entry := map[string]any{"type": item.Type, "media": mediaRef}
		if item.Caption != "" {
			entry["caption"] = item.Caption
		}
		media = append(media, entry)
	}
	params := map[string]any{"chat_id": chatID, "media": media}
	if err := ValidateMethodParams("sendMediaGroup", params); err != nil {
		return err
	}
	if len(local) > 0 {
		return b.uploadAlbum(ctx, params, local)
	}
	return b.API(ctx, "sendMediaGroup", params, nil)
}

func (b *Bot) uploadAlbum(ctx context.Context, params map[string]any, files map[string]string) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for key, value := range params {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if err := w.WriteField(key, string(encoded)); err != nil {
			return err
		}
	}
	for field, path := range files {
		resolved, err := b.resolveUploadPath(path)
		if err != nil {
			return err
		}
		f, err := os.Open(resolved)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		if !info.Mode().IsRegular() {
			f.Close()
			return errors.New("media path must be a regular file")
		}
		if info.Size() > 16<<20 {
			f.Close()
			return errors.New("media file exceeds 16 MiB limit")
		}
		part, err := w.CreateFormFile(field, filepath.Base(path))
		if err == nil {
			var n int64
			n, err = io.Copy(part, io.LimitReader(f, (16<<20)+1))
			if err == nil && n > 16<<20 {
				err = errors.New("media file exceeds 16 MiB limit")
			}
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	cfg := b.config()
	if cfg.Token == "" || strings.ContainsAny(cfg.Token, "/\\?# \t\r\n") {
		return errors.New("telegram token is empty or malformed")
	}
	responseBody, statusCode, status, err := b.doTelegram(ctx, cfg, "sendMediaGroup", w.FormDataContentType(), body.Bytes())
	if err != nil {
		return err
	}
	var envelope apiEnvelope
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		if statusCode < 200 || statusCode >= 300 {
			return fmt.Errorf("telegram HTTP status %s", status)
		}
		return err
	}
	if !envelope.OK {
		return &APIError{Method: "sendMediaGroup", Description: envelope.Description, RetryAfter: time.Duration(envelope.Parameters.RetryAfter) * time.Second}
	}
	if statusCode < 200 || statusCode >= 300 {
		return fmt.Errorf("telegram HTTP status %s", status)
	}
	return nil
}

type MediaItem struct {
	Type, Media, Caption string
}

// AnswerCallbackQuery and AnswerInlineQuery supply update-bound query IDs.
func (b *Bot) AnswerCallbackQuery(ctx context.Context, u Update, text string, alert bool) error {
	if u.CallbackQuery == nil || u.CallbackQuery.ID == "" {
		return errors.New("callback response requires a callback_query update")
	}
	return b.API(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": u.CallbackQuery.ID, "text": text, "show_alert": alert,
	}, nil)
}

func (b *Bot) AnswerInlineQuery(ctx context.Context, u Update, results any) error {
	if u.InlineQuery == nil || u.InlineQuery.ID == "" {
		return errors.New("inline response requires an inline_query update")
	}
	return b.API(ctx, "answerInlineQuery", map[string]any{"inline_query_id": u.InlineQuery.ID, "results": results}, nil)
}

// Updates retrieves Telegram updates; normally the runtime polling loop owns this.
func (b *Bot) Updates(ctx context.Context, offset, limit, timeout int) ([]Update, error) {
	var updates []Update
	err := b.API(ctx, "getUpdates", map[string]any{"offset": offset, "limit": limit, "timeout": timeout}, &updates)
	return updates, err
}

// Webhook registers a webhook URL. Off removes the webhook without changing
// the daemon's polling/webhook mode.
func (b *Bot) Webhook(ctx context.Context, url string) error {
	return b.API(ctx, "setWebhook", map[string]any{"url": url}, nil)
}

func (b *Bot) Off(ctx context.Context, dropPending bool) error {
	return b.API(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": dropPending}, nil)
}

func (b *Bot) Ban(ctx context.Context, chatID, userID int64) error {
	return b.API(ctx, "banChatMember", map[string]any{"chat_id": chatID, "user_id": userID}, nil)
}

func (b *Bot) Count(ctx context.Context, chatID int64) (int, error) {
	var count int
	err := b.API(ctx, "getChatMemberCount", map[string]any{"chat_id": chatID}, &count)
	return count, err
}

// Expand substitutes the bounded canonical placeholders in a message or
// parameter value once; text inserted from the update is never rescanned.
func Expand(value string, update Update) (string, error) {
	payload, err := json.Marshal(update)
	if err != nil {
		return "", err
	}
	var document any
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return "", err
	}
	fields, err := PayloadFields(payload)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for i := 0; i < len(value); {
		if value[i] != '{' {
			out.WriteByte(value[i])
			i++
			continue
		}
		end := strings.IndexByte(value[i+1:], '}')
		if end < 0 {
			out.WriteByte(value[i])
			i++
			continue
		}
		end += i + 1
		key := value[i+1 : end]
		if key == "" {
			out.WriteString(value[i : end+1])
			i = end + 1
			continue
		}
		replacement, ok := fields[key]
		if !ok {
			if nested, found := lookupUpdatePath(document, key); found {
				replacement, ok = scalarField(nested), scalarField(nested) != ""
			}
		}
		if !ok {
			return "", fmt.Errorf("Telegram update field %q is unavailable", key)
		}
		out.WriteString(replacement)
		i = end + 1
	}
	return out.String(), nil
}

// lookupUpdatePath resolves dot-separated object keys and [index] array
// selectors against the complete Telegram update JSON.
func lookupUpdatePath(root any, path string) (json.RawMessage, bool) {
	parts, err := splitUpdatePath(path)
	if err != nil || len(parts) == 0 {
		return nil, false
	}
	current := root
	for _, part := range parts {
		switch node := current.(type) {
		case map[string]any:
			var exists bool
			current, exists = node[part]
			if !exists {
				return nil, false
			}
		case []any:
			index, parseErr := strconv.Atoi(part)
			if parseErr != nil || index < 0 || index >= len(node) {
				return nil, false
			}
			current = node[index]
		default:
			return nil, false
		}
	}
	raw, err := json.Marshal(current)
	return raw, err == nil
}

func splitUpdatePath(path string) ([]string, error) {
	var parts []string
	for len(path) > 0 {
		if path[0] == '.' {
			path = path[1:]
			continue
		}
		end := 0
		for end < len(path) && path[end] != '.' && path[end] != '[' {
			end++
		}
		if end > 0 {
			parts = append(parts, path[:end])
			path = path[end:]
		}
		if len(path) > 0 && path[0] == '[' {
			close := strings.IndexByte(path, ']')
			if close <= 1 {
				return nil, errors.New("invalid update path index")
			}
			index := path[1:close]
			if _, err := strconv.Atoi(index); err != nil {
				return nil, errors.New("invalid update path index")
			}
			parts = append(parts, index)
			path = path[close+1:]
		}
	}
	return parts, nil
}

func (b *Bot) ForwardCurrent(ctx context.Context, u Update, destination int64) error {
	if u.Message == nil || u.Message.MessageID == 0 {
		return errors.New("forward requires a message update with message_id")
	}
	if destination == 0 {
		destination = u.Message.Chat.ID
	}
	return b.API(ctx, "forwardMessage", map[string]any{"chat_id": destination, "from_chat_id": u.Message.Chat.ID, "message_id": u.Message.MessageID}, nil)
}
func (b *Bot) CopyCurrent(ctx context.Context, u Update, destination int64) error {
	if u.Message == nil || u.Message.MessageID == 0 {
		return errors.New("copy requires a message update with message_id")
	}
	if destination == 0 {
		destination = u.Message.Chat.ID
	}
	return b.API(ctx, "copyMessage", map[string]any{"chat_id": destination, "from_chat_id": u.Message.Chat.ID, "message_id": u.Message.MessageID}, nil)
}

// Forward and Copy use the current message context.
func (b *Bot) Forward(ctx context.Context, u Update, destination int64) error {
	return b.ForwardCurrent(ctx, u, destination)
}

func (b *Bot) Copy(ctx context.Context, u Update, destination int64) error {
	return b.CopyCurrent(ctx, u, destination)
}

func (b *Bot) BanCurrent(ctx context.Context, u Update, userID int64) error {
	if u.Message == nil {
		return errors.New("ban requires a message update with a chat")
	}
	return b.Ban(ctx, u.Message.Chat.ID, userID)
}

// Actions execute in declaration order and stop at the first error.
func Actions(actions ...func() error) error {
	for _, action := range actions {
		if action != nil {
			if err := action(); err != nil {
				return err
			}
		}
	}
	return nil
}

// PayloadFields extracts only the documented scalar fields from Telegram update JSON.
// It deliberately does not expose arbitrary nested JSON paths.
func PayloadFields(payload []byte) (map[string]string, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(payload, &root); err != nil {
		return nil, err
	}
	fields := map[string]string{}
	put := func(dst string, raw json.RawMessage) {
		if value := scalarField(raw); value != "" {
			fields[dst] = value
		}
	}
	put("update_id", root["update_id"])
	known := []string{"message", "edited_message", "channel_post", "edited_channel_post", "business_message", "edited_business_message", "deleted_business_messages", "callback_query", "inline_query", "chosen_inline_result", "shipping_query", "pre_checkout_query", "my_chat_member", "chat_member", "chat_join_request", "poll", "poll_answer", "message_reaction", "message_reaction_count", "chat_boost", "removed_chat_boost", "business_connection", "purchased_paid_media", "guest_message", "widget_query", "shared_widget_query", "managed_bot", "subscription", "stopped_message_generation"}
	for _, kind := range known {
		raw, exists := root[kind]
		if !exists {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			continue
		}
		for _, key := range []string{"id", "user_id", "chat_id", "message_id", "poll_id", "invoice_payload", "data", "query"} {
			put(key, obj[key])
		}
		if id := scalarField(obj["id"]); id != "" {
			fields["event_id"], fields[kind+"_id"] = id, id
		}
		for _, nestedKey := range []string{"from", "user"} {
			var nested map[string]json.RawMessage
			if json.Unmarshal(obj[nestedKey], &nested) == nil {
				if _, ok := fields["user_id"]; !ok {
					put("user_id", nested["id"])
				}
			}
		}
		for _, nestedKey := range []string{"chat", "message"} {
			var nested map[string]json.RawMessage
			if json.Unmarshal(obj[nestedKey], &nested) != nil {
				continue
			}
			if nestedKey == "chat" {
				if _, ok := fields["chat_id"]; !ok {
					put("chat_id", nested["id"])
				}
			}
			if nestedKey == "message" {
				if _, ok := fields["message_id"]; !ok {
					put("message_id", nested["message_id"])
				}
				var chat map[string]json.RawMessage
				if json.Unmarshal(nested["chat"], &chat) == nil {
					if _, ok := fields["chat_id"]; !ok {
						put("chat_id", chat["id"])
					}
				}
			}
		}
		if kind == "message" || kind == "edited_message" || kind == "channel_post" || kind == "edited_channel_post" || kind == "business_message" || kind == "edited_business_message" {
			put("text", obj["text"])
			put("message_id", obj["message_id"])
			var chat map[string]json.RawMessage
			if json.Unmarshal(obj["chat"], &chat) == nil {
				put("chat_id", chat["id"])
			}
		}
		for _, pair := range [][2]string{{"callback_query", "callback_query_id"}, {"inline_query", "inline_query_id"}, {"shipping_query", "shipping_query_id"}, {"pre_checkout_query", "pre_checkout_query_id"}} {
			if kind == pair[0] {
				put(pair[1], obj["id"])
			}
		}
	}
	return fields, nil
}

func scalarField(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if d.Decode(&n) == nil {
		return n.String()
	}
	return ""
}

// PayloadField returns a documented scalar field or a clear error if unavailable.
func PayloadField(payload []byte, name string) (string, error) {
	fields, err := PayloadFields(payload)
	if err != nil {
		return "", err
	}
	if value, ok := fields[name]; ok {
		return value, nil
	}
	return "", fmt.Errorf("Telegram update field %q is unavailable", name)
}

// ValidateParameters validates names and required values against a fetched Telegram schema.
func ValidateParameters(method string, params map[string]any, doc *schema.Document) error {
	if doc == nil {
		return errors.New("Telegram schema is required")
	}
	canonical := canonicalMethod(method)
	var found *schema.Method
	for i := range doc.Methods {
		if canonicalMethod(doc.Methods[i].Name) == canonical {
			found = &doc.Methods[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("unknown Telegram method %q", method)
	}
	allowed := map[string]bool{}
	for _, p := range found.Parameters {
		allowed[p.Name] = true
		if p.Required {
			v, ok := params[p.Name]
			empty := false
			if text, yes := v.(string); yes && text == "" {
				empty = true
			}
			if !ok || v == nil || empty {
				return fmt.Errorf("method %s requires parameter %s", found.Name, p.Name)
			}
		}
	}
	for name := range params {
		if !allowed[name] {
			return fmt.Errorf("unknown parameter %q for method %s", name, found.Name)
		}
		value := params[name]
		if value == nil {
			continue
		}
		for _, parameter := range found.Parameters {
			if parameter.Name != name {
				continue
			}
			if !shortestSchemaTypeAccepts(parameter.Type, value) {
				return fmt.Errorf("parameter %q for method %s expects %s", name, found.Name, parameter.Type)
			}
			break
		}
	}
	return nil
}
