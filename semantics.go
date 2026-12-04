package llgo

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ValidateMethodParams enforces deterministic documented Telegram parameter constraints.
// It intentionally leaves permissions, chat state, and server-side limits to Telegram.
func ValidateMethodParams(method string, params map[string]any) error {
	method = canonicalMethod(method)
	text := func(key string, min, max int) error {
		v, ok := params[key]
		if !ok {
			return nil
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("Telegram %s %s must be a string", method, key)
		}
		n := utf8.RuneCountInString(s)
		if n < min || n > max {
			return fmt.Errorf("Telegram %s %s must contain %d..%d Unicode characters", method, key, min, max)
		}
		return nil
	}
	integer := func(key string, min, max int64) error {
		v, ok := params[key]
		if !ok {
			return nil
		}
		n, ok := numberInt(v)
		if !ok || n < min || n > max {
			return fmt.Errorf("Telegram %s %s must be an integer in %d..%d", method, key, min, max)
		}
		return nil
	}
	floating := func(key string, min, max float64) error {
		v, ok := params[key]
		if !ok {
			return nil
		}
		n, ok := numberFloat(v)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < min || n > max {
			return fmt.Errorf("Telegram %s %s must be a number in %v..%v", method, key, min, max)
		}
		return nil
	}
	list := func(key string, min, max int) error {
		v, ok := params[key]
		if !ok {
			return nil
		}
		n, isList := listLen(v)
		if !isList {
			return fmt.Errorf("Telegram %s %s must be an array", method, key)
		}
		if n < min || n > max {
			return fmt.Errorf("Telegram %s %s must contain %d..%d items", method, key, min, max)
		}
		return nil
	}
	var err error
	switch method {
	case "getUpdates":
		if err = integer("limit", 1, 100); err == nil {
			err = integer("timeout", 0, math.MaxInt64)
		}
	case "setWebhook":
		if err = integer("max_connections", 1, 100); err == nil {
			err = text("secret_token", 1, 256)
		}
		if err == nil {
			if s, ok := params["secret_token"].(string); ok {
				for _, r := range s {
					if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
						err = fmt.Errorf("Telegram setWebhook secret_token contains an unsupported character")
						break
					}
				}
			}
		}
		if err == nil {
			if s, ok := params["url"].(string); ok && s != "" {
				u, e := url.Parse(s)
				if e != nil || u.Scheme != "https" || u.Host == "" {
					err = fmt.Errorf("Telegram setWebhook url must be a valid HTTPS URL")
				}
			}
		}
		if err == nil {
			if s, ok := params["ip_address"].(string); ok && s != "" && net.ParseIP(s) == nil {
				err = fmt.Errorf("Telegram setWebhook ip_address must be a valid IP address")
			}
		}
	case "sendMessage", "editMessageText":
		err = text("text", 1, 4096)
	case "sendPhoto", "sendAudio", "sendDocument", "sendVideo", "sendAnimation", "sendVoice":
		err = text("caption", 0, 1024)
	case "editMessageCaption":
		err = text("caption", 0, 1024)
	case "answerCallbackQuery":
		if err = text("text", 0, 200); err == nil {
			err = integer("cache_time", 0, math.MaxInt64)
		}
	case "sendMediaGroup":
		if err = list("media", 2, 10); err == nil {
			err = validateGoMedia(params["media"])
		}
	case "answerInlineQuery":
		if err = list("results", 0, 50); err == nil {
			err = text("next_offset", 0, 64)
		}
	case "sendPoll":
		if err = text("question", 1, 300); err == nil {
			err = list("options", 2, 10)
		}
		if err == nil {
			err = text("explanation", 0, 200)
		}
		if err == nil {
			err = integer("open_period", 5, 600)
		}
	case "sendDice":
		if s, ok := params["emoji"].(string); ok && !oneOf(s, "🎲", "🎯", "🏀", "⚽", "🎰", "🏈") {
			err = fmt.Errorf("Telegram sendDice emoji must be one of 🎲, 🎯, 🏀, ⚽, 🎰, or 🏈")
		}
	case "sendChatAction":
		if s, ok := params["action"].(string); ok && !oneOf(s, "typing", "upload_photo", "record_video", "upload_video", "record_voice", "upload_voice", "upload_document", "choose_sticker", "find_location", "record_video_note", "upload_video_note") {
			err = fmt.Errorf("Telegram sendChatAction action %q is not supported", s)
		}
	case "sendVideoNote":
		err = integer("length", 1, 640)
	case "setMyName":
		err = text("name", 0, 64)
	case "setMyDescription":
		err = text("description", 0, 512)
	case "setMyShortDescription":
		err = text("short_description", 0, 120)
	case "setChatTitle":
		err = text("title", 1, 128)
	case "setChatDescription":
		err = text("description", 0, 255)
	case "sendLocation", "editMessageLiveLocation":
		if err = floating("latitude", -90, 90); err == nil {
			err = floating("longitude", -180, 180)
		}
		if err == nil {
			err = floating("horizontal_accuracy", 0, 1500)
		}
		if err == nil {
			err = integer("live_period", 60, 86400)
		}
	case "setMyCommands":
		if err = list("commands", 1, 100); err == nil {
			err = validateGoCommands(params["commands"])
		}
	case "answerPreCheckoutQuery", "answerShippingQuery":
		if ok, present := params["ok"].(bool); present && !ok {
			if s, _ := params["error_message"].(string); strings.TrimSpace(s) == "" {
				err = fmt.Errorf("Telegram %s requires error_message when ok is false", method)
			}
		}
	case "editMessageReplyMarkup":
	}
	if err != nil {
		return err
	}
	if method == "editMessageText" || method == "editMessageCaption" || method == "editMessageReplyMarkup" || method == "editMessageLiveLocation" {
		if err := validateGoEditTarget(params); err != nil {
			return err
		}
	}
	for name, value := range params {
		if s, ok := value.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "file(") {
			if err := validateGoFileReference(s); err != nil {
				return fmt.Errorf("Telegram parameter %s: %w", name, err)
			}
		}
	}
	return nil
}

func numberInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		if uint64(n) <= math.MaxInt64 {
			return int64(n), true
		}
	case uint64:
		if n <= math.MaxInt64 {
			return int64(n), true
		}
	case float64:
		if n == math.Trunc(n) && n >= math.MinInt64 && n <= math.MaxInt64 {
			return int64(n), true
		}
	case json.Number:
		n2, err := n.Int64()
		return n2, err == nil
	}
	return 0, false
}
func numberFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, e := n.Float64()
		return f, e == nil
	}
	return 0, false
}
func listLen(v any) (int, bool) {
	if v == nil {
		return 0, false
	}
	r := reflect.ValueOf(v)
	if r.Kind() == reflect.Slice || r.Kind() == reflect.Array {
		return r.Len(), true
	}
	return 0, false
}
func oneOf(s string, options ...string) bool {
	for _, v := range options {
		if s == v {
			return true
		}
	}
	return false
}
func validateGoEditTarget(p map[string]any) error {
	_, in := p["inline_message_id"]
	_, chat := p["chat_id"]
	_, msg := p["message_id"]
	if in && (chat || msg) {
		return fmt.Errorf("Telegram inline_message_id and chat_id/message_id are mutually exclusive")
	}
	if !in && (!chat || !msg || p["chat_id"] == "" || p["message_id"] == "") {
		return fmt.Errorf("Telegram edit method requires either inline_message_id or chat_id with message_id")
	}
	return nil
}
func validateGoMedia(v any) error {
	if v == nil {
		return nil
	}
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	var media []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b, &media) != nil {
		return nil
	}
	if len(media) == 0 {
		return nil
	}
	base := media[0].Type
	for _, m := range media {
		if m.Type == "" {
			return fmt.Errorf("Telegram media group item type is required")
		}
		if base == "audio" || base == "document" {
			if m.Type != base {
				return fmt.Errorf("Telegram %s media groups cannot contain %s items", base, m.Type)
			}
			continue
		}
		if m.Type != "photo" && m.Type != "video" {
			return fmt.Errorf("Telegram media groups can contain only photo/video, audio-only, or document-only items")
		}
	}
	return nil
}
func validateGoCommands(v any) error {
	if v == nil {
		return nil
	}
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	var commands []struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if json.Unmarshal(b, &commands) != nil {
		return nil
	}
	for _, c := range commands {
		if n := utf8.RuneCountInString(c.Command); n < 1 || n > 32 {
			return fmt.Errorf("Telegram command must contain 1..32 Unicode characters")
		}
		if n := utf8.RuneCountInString(c.Description); n < 1 || n > 256 {
			return fmt.Errorf("Telegram command description must contain 1..256 Unicode characters")
		}
	}
	return nil
}
func validateGoFileReference(v string) error {
	s := strings.TrimSpace(v)
	if !strings.HasPrefix(s, "file(") || !strings.HasSuffix(s, ")") {
		return fmt.Errorf("invalid file reference")
	}
	inner := strings.TrimSpace(s[5 : len(s)-1])
	if len(inner) >= 2 && inner[0] == '"' && inner[len(inner)-1] == '"' {
		inner = inner[1 : len(inner)-1]
	}
	if inner == "" || strings.ContainsRune(inner, 0) {
		return fmt.Errorf("file reference is empty or contains NUL")
	}
	if strings.HasPrefix(inner, "attach://") || strings.HasPrefix(inner, "file_id:") {
		return nil
	}
	if u, e := url.Parse(inner); e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return nil
	}
	if filepath.IsAbs(inner) {
		info, e := os.Stat(inner)
		if e != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("local file %q is not readable", inner)
		}
	}
	return nil
}

// validateGeneratedMethodParams enforces the checked-in API parameter contract
// before any request is sent. Type unions in generated metadata are accepted.
func validateGeneratedMethodParams(method string, params map[string]any) error {
	fields, known := shortestGeneratedParameters[method]
	if !known {
		return nil
	}
	allowed := make(map[string]bool, len(fields))
	for _, name := range fields {
		allowed[name] = true
	}
	for name := range params {
		if !allowed[name] {
			return fmt.Errorf("Telegram %s has unknown parameter %q", method, name)
		}
	}
	if len(params) > 0 {
		for _, name := range shortestGeneratedRequired[method] {
			v, ok := params[name]
			if !ok || v == nil || v == "" {
				return fmt.Errorf("Telegram %s requires parameter %q", method, name)
			}
		}
	}
	for name, value := range params {
		types, ok := generatedParameterTypes[method][name]
		if !ok || value == nil {
			continue
		}
		if !matchesTelegramType(value, types) {
			return fmt.Errorf("Telegram %s parameter %q must match %s", method, name, types)
		}
		if err := validateRecursiveTelegramObject(value, types, name); err != nil {
			return fmt.Errorf("Telegram %s parameter %q: %w", method, name, err)
		}
		if strings.Contains(types, "InlineKeyboardMarkup") || strings.Contains(types, "ReplyKeyboardMarkup") || types == "KeyboardButton" {
			if err := validateKeyboardObject(value, name); err != nil {
				return fmt.Errorf("Telegram %s parameter %q: %w", method, name, err)
			}
		}
		if name == "media" && method == "sendMediaGroup" {
			if err := validateMediaGroupItems(value); err != nil {
				return fmt.Errorf("Telegram %s parameter %q: %w", method, name, err)
			}
		}
	}
	return nil
}

// validateKeyboardObject validates known keyboard object fields recursively.
// It is deliberately scoped to keyboard types in checked-in method metadata.
func validateKeyboardObject(value any, path string) error {
	obj, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	if err := rejectUnknownObjectFields(obj, path, map[string]bool{
		"inline_keyboard": true, "keyboard": true, "resize_keyboard": true,
		"one_time_keyboard": true, "input_field_placeholder": true, "selective": true,
		"is_persistent": true, "remove_keyboard": true, "force_reply": true,
		"custom_title": true,
	}); err != nil {
		return err
	}
	if rows, exists := obj["inline_keyboard"]; exists {
		if err := validateKeyboardRows(rows, path+".inline_keyboard", true); err != nil {
			return err
		}
	}
	if rows, exists := obj["keyboard"]; exists {
		if err := validateKeyboardRows(rows, path+".keyboard", false); err != nil {
			return err
		}
	}
	if _, direct := generatedParameterTypes["savePreparedKeyboardButton"]["button"]; direct {
		if _, hasText := obj["text"]; hasText {
			return validateKeyboardButton(obj, path, false)
		}
	}
	return nil
}

func validateKeyboardRows(value any, path string, inline bool) error {
	rows, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s must be an array of rows", path)
	}
	for i, rawRow := range rows {
		row, ok := rawRow.([]any)
		if !ok {
			return fmt.Errorf("%s[%d] must be an array", path, i)
		}
		for j, rawButton := range row {
			button, ok := rawButton.(map[string]any)
			if !ok {
				return fmt.Errorf("%s[%d][%d] must be an object", path, i, j)
			}
			if err := validateKeyboardButton(button, fmt.Sprintf("%s[%d][%d]", path, i, j), inline); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateKeyboardButton(button map[string]any, path string, inline bool) error {
	allowed := map[string]bool{"text": true, "request_user": true, "request_users": true, "request_chat": true, "request_contact": true, "request_location": true, "request_poll": true, "web_app": true, "callback_data": true, "callback_game": true, "url": true, "login_url": true, "switch_inline_query": true, "switch_inline_query_current_chat": true, "switch_inline_query_chosen_chat": true, "copy_text": true, "style": true, "icon_custom_emoji_id": true}
	if err := rejectUnknownObjectFields(button, path, allowed); err != nil {
		return err
	}
	text, ok := button["text"].(string)
	if !ok || text == "" {
		return fmt.Errorf("%s.text must be a non-empty string", path)
	}
	actions := []string{"request_user", "request_users", "request_chat", "request_contact", "request_location", "request_poll", "web_app", "callback_data", "callback_game", "url", "login_url", "switch_inline_query", "switch_inline_query_current_chat", "switch_inline_query_chosen_chat", "copy_text"}
	count := 0
	for _, action := range actions {
		if _, ok := button[action]; ok {
			count++
		}
	}
	if count > 1 {
		return fmt.Errorf("%s specifies conflicting button actions", path)
	}
	if inline {
		if count != 1 {
			return fmt.Errorf("%s must specify exactly one inline button action", path)
		}
	} else if button["callback_data"] != nil || button["callback_game"] != nil || button["url"] != nil || button["login_url"] != nil || button["switch_inline_query"] != nil || button["switch_inline_query_current_chat"] != nil || button["switch_inline_query_chosen_chat"] != nil || button["copy_text"] != nil {
		return fmt.Errorf("%s uses an inline-only button action in a reply keyboard", path)
	}
	if legacy, hasLegacy := button["request_user"]; hasLegacy {
		if _, hasCanonical := button["request_users"]; hasCanonical {
			return fmt.Errorf("%s specifies both request_user and request_users", path)
		}
		obj, valid := legacy.(map[string]any)
		if !valid {
			return fmt.Errorf("%s.request_user must be an object", path)
		}
		if err := rejectUnknownObjectFields(obj, path+".request_user", map[string]bool{"request_id": true, "user_is_bot": true, "user_is_premium": true, "max_quantity": true, "request_name": true, "request_username": true, "request_photo": true, "@type": true}); err != nil {
			return err
		}
	}
	if canonical, ok := button["request_users"]; ok {
		obj, valid := canonical.(map[string]any)
		if !valid {
			return fmt.Errorf("%s.request_users must be an object", path)
		}
		if err := rejectUnknownObjectFields(obj, path+".request_users", map[string]bool{"request_id": true, "user_is_bot": true, "user_is_premium": true, "max_quantity": true, "request_name": true, "request_username": true, "request_photo": true}); err != nil {
			return err
		}
	}
	if requestChat, ok := button["request_chat"].(map[string]any); ok {
		if err := rejectUnknownObjectFields(requestChat, path+".request_chat", map[string]bool{"request_id": true, "chat_is_channel": true, "chat_is_forum": true, "chat_has_username": true, "chat_is_created": true, "user_administrator_rights": true, "bot_administrator_rights": true, "bot_is_member": true, "request_title": true, "request_username": true, "request_photo": true}); err != nil {
			return err
		}
	}
	return nil
}

func rejectUnknownObjectFields(obj map[string]any, path string, allowed map[string]bool) error {
	for key := range obj {
		if !allowed[key] {
			return fmt.Errorf("%s has unknown field %q", path, key)
		}
	}
	return nil
}

func validateMediaGroupItems(value any) error {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	allowedByType := map[string]map[string]bool{
		"photo":    {"type": true, "media": true, "caption": true, "parse_mode": true, "caption_entities": true, "show_caption_above_media": true, "has_spoiler": true},
		"video":    {"type": true, "media": true, "thumbnail": true, "cover": true, "start_timestamp": true, "caption": true, "parse_mode": true, "caption_entities": true, "show_caption_above_media": true, "width": true, "height": true, "duration": true, "supports_streaming": true, "has_spoiler": true},
		"audio":    {"type": true, "media": true, "thumbnail": true, "caption": true, "parse_mode": true, "caption_entities": true, "duration": true, "performer": true, "title": true},
		"document": {"type": true, "media": true, "thumbnail": true, "caption": true, "parse_mode": true, "caption_entities": true, "disable_content_type_detection": true},
	}
	for i, raw := range items {
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("media[%d] must be an object", i)
		}
		typ, _ := obj["type"].(string)
		allowed, exists := allowedByType[typ]
		if !exists {
			return fmt.Errorf("media[%d].type must be photo, video, audio, or document", i)
		}
		if err := rejectUnknownObjectFields(obj, fmt.Sprintf("media[%d]", i), allowed); err != nil {
			return err
		}
		if media, exists := obj["media"]; !exists || media == nil || media == "" {
			return fmt.Errorf("media[%d].media is required", i)
		}
		if caption, exists := obj["caption"]; exists {
			text, ok := caption.(string)
			if !ok {
				return fmt.Errorf("media[%d].caption must be a string", i)
			}
			if n := utf8.RuneCountInString(text); n > 1024 {
				return fmt.Errorf("media[%d].caption must contain at most 1024 Unicode characters", i)
			}
		}
		if entities, exists := obj["caption_entities"]; exists {
			if err := validateMessageEntities(entities, fmt.Sprintf("media[%d].caption_entities", i)); err != nil {
				return err
			}
		}
		fieldTypes := map[string]string{
			"thumbnail": "String", "cover": "String", "start_timestamp": "Integer", "show_caption_above_media": "Boolean",
			"width": "Integer", "height": "Integer", "duration": "Integer", "supports_streaming": "Boolean",
			"has_spoiler": "Boolean", "disable_content_type_detection": "Boolean", "performer": "String", "title": "String",
		}
		for name, expectedType := range fieldTypes {
			if field, exists := obj[name]; exists && field != nil && !matchesTelegramType(field, expectedType) {
				return fmt.Errorf("media[%d].%s must be %s", i, name, expectedType)
			}
		}
	}
	return nil
}

func matchesTelegramType(v any, types string) bool {
	for _, typ := range strings.Split(types, "|") {
		switch strings.TrimSpace(typ) {
		case "String":
			_, ok := v.(string)
			if ok {
				return true
			}
		case "Boolean":
			_, ok := v.(bool)
			if ok {
				return true
			}
		case "Integer":
			if _, ok := numberInt(v); ok {
				return true
			}
			if text, ok := v.(string); ok {
				if _, err := strconv.ParseInt(text, 10, 64); err == nil {
					return true
				}
			}
		case "Float":
			if _, ok := numberFloat(v); ok {
				return true
			}
		case "Array of String", "Array of Integer", "Array of Integer or String":
			if _, ok := listLen(v); ok {
				return true
			}
		default:
			if _, ok := v.(map[string]any); ok {
				return true
			}
			if _, ok := listLen(v); ok {
				return true
			}
		}
	}
	return false
}
