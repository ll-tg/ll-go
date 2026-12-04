package llgo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ll-tg/ll-go/lib/schema"
)

func conformanceSchema() *schema.Document {
	return &schema.Document{Version: "Bot API 99.0", Methods: []schema.Method{
		{Name: "sendMessage", Parameters: []schema.Parameter{{Name: "chat_id", Type: "Integer", Required: true}, {Name: "text", Type: "String", Required: true}}},
		{Name: "sendPhoto", Parameters: []schema.Parameter{{Name: "chat_id", Type: "Integer", Required: true}, {Name: "caption", Type: "String"}, {Name: "photo", Type: "String", Required: true}}},
		{Name: "sendLocation", Parameters: []schema.Parameter{{Name: "chat_id", Type: "Integer", Required: true}, {Name: "latitude", Type: "Float", Required: true}, {Name: "longitude", Type: "Float", Required: true}}},
		{Name: "getChatMemberCount", Parameters: []schema.Parameter{{Name: "chat_id", Type: "Integer", Required: true}}},
	}}
}

func TestShortestConformanceValidForms(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want func(*ShortestProgram) bool
	}{
		{"reply", `/start "Hello {text}"`, func(p *ShortestProgram) bool { return p.Routes[0].Text == "Hello {text}" }},
		{"multiline", "/say \"First line\nSecond line\"", func(p *ShortestProgram) bool { return strings.Contains(p.Routes[0].Text, "\n") }},
		{"modifiers", `/send "Hello" mute HTML pin`, func(p *ShortestProgram) bool {
			return p.Routes[0].Modifiers.ParseMode == HTML && p.Routes[0].Modifiers.DisableNotification && p.Routes[0].Pin
		}},
		{"keyboard", `/send "Choose" [Yes:yes, No:no]`, func(p *ShortestProgram) bool { return p.Routes[0].Modifiers.ReplyMarkup != nil }},
		{"poll", `/poll "Tea?" [Yes, No]`, func(p *ShortestProgram) bool { return p.Routes[0].Method == "sendPoll" }},
		{"album", `/album [photo:https://example.com/a.jpg, video:BAACAg]`, func(p *ShortestProgram) bool { return p.Routes[0].Method == "sendMediaGroup" }},
		{"sequence", `/welcome "Welcome" | photo:https://example.com/a.jpg "A photo"`, func(p *ShortestProgram) bool { return len(p.Routes[0].Sequence) == 2 }},
		{"callback", `callback_query "Received" alert`, func(p *ShortestProgram) bool { return p.Routes[0].Alert && p.Routes[0].Method == "answerCallbackQuery" }},
		{"inline", `inline_query []`, func(p *ShortestProgram) bool { return p.Routes[0].Method == "answerInlineQuery" }},
		{"payload", `callback_query:approve "Approved"`, func(p *ShortestProgram) bool { return p.Routes[0].Payload == "approve" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseShortestSyntax(tc.src)
			if err != nil || p == nil || len(p.Routes) != 1 || !tc.want(p) {
				t.Fatalf("ParseShortestSyntax(%q) = %#v, %v", tc.src, p, err)
			}
		})
	}
}

func TestShortestPollCompactModifiersReachTelegramFields(t *testing.T) {
	program, err := ParseShortestSyntax(`/poll "Tea?" [Yes, No] MarkdownV2 quiet`)
	if err != nil {
		t.Fatal(err)
	}
	route := program.Routes[0]
	if route.PollParseMode != MarkdownV2 {
		t.Fatalf("poll parse mode = %q, want MarkdownV2", route.PollParseMode)
	}
	if route.PollDisableNotification == nil || !*route.PollDisableNotification {
		t.Fatalf("poll notification modifier = %#v, want true", route.PollDisableNotification)
	}
	options, ok := route.Args[1].([]string)
	if !ok {
		t.Fatalf("poll options have type %T", route.Args[1])
	}
	params, err := shortestPollParams(route, -100, "Tea?", options)
	if err != nil {
		t.Fatal(err)
	}
	if params["question_parse_mode"] != "MarkdownV2" || params["disable_notification"] != true {
		t.Fatalf("poll params do not contain compact modifiers: %#v", params)
	}

	notifyProgram, err := ParseShortestSyntax(`/poll "Tea?" [Yes, No] notify`)
	if err != nil {
		t.Fatal(err)
	}
	notification := notifyProgram.Routes[0].PollDisableNotification
	if notification == nil || *notification {
		t.Fatalf("notify modifier = %#v, want explicit false", notification)
	}
}

func TestShortestSendSupportsQuotedKeyboardAndJSONReplyMarkup(t *testing.T) {
	keyboard, err := ParseShortestSyntax(`/send "Choose" ["Primary: ready":"callback:with, punctuation"]`)
	if err != nil {
		t.Fatal(err)
	}
	markup, ok := keyboard.Routes[0].Modifiers.ReplyMarkup.(InlineKeyboardMarkup)
	if !ok || len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 {
		t.Fatalf("keyboard markup = %#v", keyboard.Routes[0].Modifiers.ReplyMarkup)
	}
	button := markup.InlineKeyboard[0][0]
	if button.Text != "Primary: ready" || button.CallbackData != "callback:with, punctuation" {
		t.Fatalf("quoted keyboard components = %#v", button)
	}

	jsonMarkup, err := ParseShortestSyntax(`/send "Choose" {"inline_keyboard":[[{"text":"Yes","callback_data":"yes"}]]}`)
	if err != nil {
		t.Fatal(err)
	}
	object, ok := jsonMarkup.Routes[0].Modifiers.ReplyMarkup.(map[string]any)
	if !ok || object["inline_keyboard"] == nil {
		t.Fatalf("JSON reply markup = %#v", jsonMarkup.Routes[0].Modifiers.ReplyMarkup)
	}

	entities, err := ParseShortestSyntax(`/send "Hello" [{"type":"bold","offset":0,"length":5}]`)
	if err != nil {
		t.Fatal(err)
	}
	entityList, ok := entities.Routes[0].Modifiers.Entities.([]any)
	if !ok || len(entityList) != 1 {
		t.Fatalf("JSON message entities = %#v", entities.Routes[0].Modifiers.Entities)
	}
}

func TestGenericShortestArgumentsInferContextChatID(t *testing.T) {
	route := ShortestRoute{
		SchemaParameters: []string{"chat_id", "action"},
		SchemaRequired:   []string{"chat_id", "action"},
	}
	params, err := genericShortestParamsForRoute("sendChatAction", []any{"typing"}, 42, Update{}, route)
	if err != nil {
		t.Fatal(err)
	}
	if params["chat_id"] != int64(42) || params["action"] != "typing" {
		t.Fatalf("contextual parameters = %#v", params)
	}
}

func TestMediaModifiersAndCanonicalCaptionOrder(t *testing.T) {
	program, err := ParseShortestSyntax(`/video "A caption" https://example.com/video.mp4 MarkdownV2 mute`)
	if err != nil {
		t.Fatal(err)
	}
	route := program.Routes[0]
	if len(route.Args) != 2 || route.Args[0] != "A caption" || route.Args[1] != "https://example.com/video.mp4" {
		t.Fatalf("video positional values = %#v", route.Args)
	}
	if route.Modifiers.ParseMode != MarkdownV2 || !route.Modifiers.DisableNotification {
		t.Fatalf("video modifiers = %#v", route.Modifiers)
	}
}

func TestShortestSequenceSendsMessageWithoutReplyAndDirectPinExecutes(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	defer server.Close()
	bot := &Bot{cfg: Config{Token: "123:TEST"}, http: &http.Client{Transport: rewriteRoundTripper{url: server.URL, base: http.DefaultTransport}}}
	update := Update{Message: &Message{Chat: Chat{ID: 42}, MessageID: 7}}
	sequence, err := ParseShortestSyntax(`/welcome "Welcome" | photo:https://example.com/a.jpg "A photo"`)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range sequence.Routes[0].Sequence {
		if err := runShortestAction(context.Background(), bot, update, sequence.Routes[0], action.Method, action.Args); err != nil {
			t.Fatal(err)
		}
	}
	if len(paths) != 2 || paths[0] != "/bot123:TEST/sendMessage" {
		t.Fatalf("sequence request paths = %#v", paths)
	}
	if _, exists := bodies[0]["reply_parameters"]; exists {
		t.Fatalf("sequence's initial send became a reply: %#v", bodies[0])
	}
	if bodies[1]["caption"] != "A photo" {
		t.Fatalf("sequence media caption = %#v", bodies[1])
	}

	paths, bodies = nil, nil
	program, err := ParseShortestSyntax(`/send "Pinned" mute pin`)
	if err != nil {
		t.Fatal(err)
	}
	if err := runShortestAction(context.Background(), bot, update, program.Routes[0], program.Routes[0].Method, program.Routes[0].Args); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || !strings.HasSuffix(paths[0], "/sendMessage") || !strings.HasSuffix(paths[1], "/pinChatMessage") {
		t.Fatalf("direct pin request paths = %#v", paths)
	}

	paths, bodies = nil, nil
	mediaProgram, err := ParseShortestSyntax(`/video "A caption" https://example.com/video.mp4 MarkdownV2 mute`)
	if err != nil {
		t.Fatal(err)
	}
	mediaRoute := mediaProgram.Routes[0]
	if err := runShortestAction(context.Background(), bot, update, mediaRoute, mediaRoute.Method, mediaRoute.Args); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0]["caption"] != "A caption" || bodies[0]["video"] != "https://example.com/video.mp4" || bodies[0]["parse_mode"] != "MarkdownV2" || bodies[0]["disable_notification"] != true {
		t.Fatalf("media request parameters = %#v", bodies)
	}
}

func TestShortestConformanceInvalidForms(t *testing.T) {
	cases := []string{
		`event:start "no"`, `route /start "no"`,
		`/send text=value`, `/send sendMessage("x")`, `/photo https://example.com/a.jpg "caption"`,
		`/poll "Tea?" [only]`, `/album [photo:a]`, `inline_query [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 51]`,
		`/send "x" HTML HTML`, `/send "x" unsupported`, `callback_query "x" nope`,
	}
	for _, src := range cases {
		if _, err := ParseShortestSyntax(src); err == nil {
			t.Errorf("invalid shortest form accepted: %q", src)
		}
	}
}

func TestShortestSlashRouteMatchesEditedMessage(t *testing.T) {
	var update Update
	if err := json.Unmarshal([]byte(`{"edited_message":{"message_id":8,"chat":{"id":-7},"text":"/start"}}`), &update); err != nil {
		t.Fatal(err)
	}
	if !shortestRouteMatches(ShortestRoute{Pattern: "/start"}, update) {
		t.Fatal("/start did not match an edited_message update")
	}
}

func TestShortestEditAcceptsUsernameChatTarget(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode edit request: %v", err)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	bot := &Bot{cfg: Config{Token: "123:TEST"}, http: &http.Client{Transport: rewriteRoundTripper{url: server.URL, base: http.DefaultTransport}}}
	program, err := ParseShortestSyntax(`/edit "Updated" @example 7`)
	if err != nil {
		t.Fatal(err)
	}
	route := program.Routes[0]
	if err := runShortestAction(context.Background(), bot, Update{}, route, route.Method, route.Args); err != nil {
		t.Fatal(err)
	}
	if body["chat_id"] != "@example" || body["message_id"] != float64(7) || body["text"] != "Updated" {
		t.Fatalf("username edit request = %#v", body)
	}
}

func TestSchemaBackedValidationChecksNamesRequiredAndTypes(t *testing.T) {
	doc := conformanceSchema()
	if err := ValidateParameters("sendMessage", map[string]any{"chat_id": int64(1), "text": "ok"}, doc); err != nil {
		t.Fatalf("valid parameters rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"missing", map[string]any{"chat_id": int64(1)}},
		{"unknown", map[string]any{"chat_id": int64(1), "text": "ok", "bogus": true}},
		{"wrong type", map[string]any{"chat_id": "not-an-integer", "text": "ok"}},
	} {
		if err := ValidateParameters("sendMessage", tc.params, doc); err == nil {
			t.Errorf("%s parameters unexpectedly accepted", tc.name)
		}
	}
}

func TestSchemaFetchUsesAuthoritativeURLAndRejectsMalformedResponse(t *testing.T) {
	if schema.URL != "https://raw.githubusercontent.com/ll-tg/api/main/api.min.json" {
		t.Fatalf("schema URL changed: %s", schema.URL)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"Bot API 1.0","methods":{},"types":{}}`))
	}))
	defer ts.Close()
	client := ts.Client()
	client.Transport = rewriteRoundTripper{url: ts.URL, base: http.DefaultTransport}
	if _, err := schema.Fetch(context.Background(), client); err == nil {
		t.Fatal("malformed schema unexpectedly accepted")
	}
}

type rewriteRoundTripper struct {
	url  string
	base http.RoundTripper
}

func (r rewriteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(r.url, "http://")
	return r.base.RoundTrip(clone)
}

func TestExpandIsSinglePassAndMissingFieldsError(t *testing.T) {
	u := Update{Message: &Message{Chat: Chat{ID: 42}, MessageID: 7, Text: "{chat_id}"}}
	got, err := Expand("{text}", u)
	if err != nil || got != "{chat_id}" {
		t.Fatalf("single-pass expansion = %q, %v", got, err)
	}
	if _, err := Expand("{missing}", u); err == nil {
		t.Fatal("missing placeholder accepted")
	}
}

func TestUploadPathSafetyAndLauncherSourceRestrictions(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ok.jpg"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	bot := &Bot{cfg: Config{FileRoot: root}}
	if _, err := bot.resolveUploadPath("ok.jpg"); err != nil {
		t.Fatalf("safe upload rejected: %v", err)
	}
	if _, err := bot.resolveUploadPath("../ok.jpg"); err == nil {
		t.Fatal("traversal accepted")
	}
	if err := validateGoFileReference(`file("relative.jpg")`); err != nil {
		t.Fatalf("file reference rejected: %v", err)
	}
}

func TestLocalMediaMultipartUsesJSONFieldsAndRetries429(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"retry","parameters":{"retry_after":0}}`))
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart form: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if got := r.FormValue("chat_id"); got != "42" {
			t.Errorf("chat_id field = %q, want JSON scalar encoding 42", got)
		}
		var markup map[string]any
		if err := json.Unmarshal([]byte(r.FormValue("reply_markup")), &markup); err != nil {
			t.Errorf("reply_markup is not JSON: %v (value %q)", err, r.FormValue("reply_markup"))
		}
		if _, header := r.MultipartForm.File["photo"]; !header {
			t.Error("multipart photo file is missing")
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	bot := &Bot{cfg: Config{Token: "123:TEST", FileRoot: root, Telegram429MaxRetries: 1}, http: &http.Client{Transport: rewriteRoundTripper{url: server.URL, base: http.DefaultTransport}}}
	err := bot.SendPhoto(context.Background(), MediaArgs{
		ChatID: 42, Caption: "caption", Media: "photo.jpg",
		ReplyMarkup: InlineKeyboardMarkup{InlineKeyboard: [][]InlineButton{{Button("Yes", "yes")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("multipart attempts = %d, want one retry after 429", attempts)
	}
}

func TestExpandSupportsArbitraryNestedPathsAndArrayIndexes(t *testing.T) {
	var update Update
	if err := json.Unmarshal([]byte(`{"update_id":9,"message":{"chat":{"id":42},"entities":[{"type":"mention"},{"type":"url"}]}}`), &update); err != nil {
		t.Fatal(err)
	}
	got, err := Expand("chat={message.chat.id} type={message.entities[1].type}", update)
	if err != nil || got != "chat=42 type=url" {
		t.Fatalf("nested expansion = %q, %v", got, err)
	}
	if _, err := Expand("{message.entities[8].type}", update); err == nil {
		t.Fatal("missing nested path unexpectedly accepted")
	}
}

func TestLegacyTelegramMethodAliasesCanonicalize(t *testing.T) {
	if got := canonicalMethod("kickChatMember"); got != "banChatMember" {
		t.Fatalf("kickChatMember canonicalized to %q", got)
	}
	if got := canonicalMethod("getChatMembersCount"); got != "getChatMemberCount" {
		t.Fatalf("getChatMembersCount canonicalized to %q", got)
	}
}

func TestSchemaAwareShortestPositionsAcceptGenericArraysAndRejectFractionalIntegers(t *testing.T) {
	doc := &schema.Document{Version: "Bot API 99.0", Methods: []schema.Method{
		{Name: "sendChatAction", Parameters: []schema.Parameter{
			{Name: "business_connection_id", Type: "String"},
			{Name: "chat_id", Type: "Integer", Required: true},
			{Name: "message_thread_id", Type: "Integer"},
			{Name: "action", Type: "String", Required: true},
		}},
		{Name: "setThings", Parameters: []schema.Parameter{{Name: "items", Type: "Array of CustomThing", Required: true}}},
		{Name: "setNumber", Parameters: []schema.Parameter{{Name: "number", Type: "Integer", Required: true}}},
	}}

	program, err := ParseShortestSyntaxWithSchema("/chat-action null 4 typing", doc)
	if err != nil {
		t.Fatalf("chat_id-inferred action with optional positional fields was rejected: %v", err)
	}
	params, err := genericShortestParamsForRoute("sendChatAction", program.Routes[0].Args, 42, Update{}, program.Routes[0])
	if err != nil {
		t.Fatalf("chat-action positional values did not map to runtime fields: %v", err)
	}
	if params["chat_id"] != int64(42) || params["message_thread_id"] != float64(4) || params["action"] != "typing" {
		t.Fatalf("chat-action runtime parameters = %#v", params)
	}
	if _, err := ParseShortestSyntaxWithSchema(`/set-things [{"id":1}]`, doc); err != nil {
		t.Fatalf("array of an arbitrary schema object type was rejected: %v", err)
	}
	if _, err := ParseShortestSyntaxWithSchema(`/set-things [1]`, doc); err == nil {
		t.Fatal("invalid array element accepted for an object-array schema parameter")
	}
	if _, err := ParseShortestSyntaxWithSchema(`/set-things "not-an-array"`, doc); err == nil {
		t.Fatal("scalar accepted for an Array schema parameter")
	}
	if _, err := ParseShortestSyntaxWithSchema("/set-number 2", doc); err != nil {
		t.Fatalf("integral numeric literal rejected for Integer parameter: %v", err)
	}
	if _, err := ParseShortestSyntaxWithSchema("/set-number 2.5", doc); err == nil {
		t.Fatal("fractional numeric literal accepted for Integer parameter")
	}
	if _, err := ParseShortestSyntaxWithSchema("/set-number null", doc); err == nil {
		t.Fatal("null accepted for a required Integer parameter")
	}
}
