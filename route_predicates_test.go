package llgo

import (
	"context"
	"encoding/json"
	"testing"
)

func TestTextRegexRouteMatchesOrdinaryTextOnly(t *testing.T) {
	calls := 0
	route, err := TextRegex(`\bhello\s+world\b`, func(context.Context, Update, *Bot) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"contains match", "say hello world!", true},
		{"command excluded", "/hello world", false},
		{"no match", "goodbye", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matched, err := route(context.Background(), Update{Message: &Message{Text: tc.text}}, nil)
			if err != nil || matched != tc.want {
				t.Fatalf("matched = %v, err = %v; want %v", matched, err, tc.want)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("handler calls = %d, want 1", calls)
	}
	if _, err := TextRegex("[", func(context.Context, Update, *Bot) error { return nil }); err == nil {
		t.Fatal("invalid regular expression accepted")
	}
	if _, err := TextRegexMatch("("); err == nil {
		t.Fatal("invalid predicate regular expression accepted")
	}
}

func TestTextGlobRouteUsesPathMatchSemantics(t *testing.T) {
	route, err := TextGlob("hello/*[0-9]", func(context.Context, Update, *Bot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"hello/world7", true},
		{"hello/world", false},
		{"hello/a/b7", false},
		{"/hello/world7", false},
	} {
		matched, err := route(context.Background(), Update{Message: &Message{Text: tc.text}}, nil)
		if err != nil || matched != tc.want {
			t.Errorf("glob match %q = %v, %v; want %v", tc.text, matched, err, tc.want)
		}
	}
	if _, err := TextGlob("[", func(context.Context, Update, *Bot) error { return nil }); err == nil {
		t.Fatal("invalid glob accepted")
	}
}

func TestCompoundUpdatePredicatesShortCircuitAndCompose(t *testing.T) {
	textMatch, err := TextRegexMatch(`^hello`)
	if err != nil {
		t.Fatal(err)
	}
	update := Update{Message: &Message{Text: "hello there"}}
	if !All(EventIs("message"), textMatch)(update) {
		t.Fatal("All did not accept update satisfying both predicates")
	}
	if Any(CommandEquals("start"), TextEquals("different"), textMatch)(update) != true {
		t.Fatal("Any did not accept update satisfying a predicate")
	}
	if Not(textMatch)(update) {
		t.Fatal("Not accepted update matching its predicate")
	}
	if !Not(CommandEquals("start"))(update) {
		t.Fatal("Not rejected update failing its predicate")
	}
	if !All()(update) || Any()(update) || Not(nil)(update) {
		t.Fatal("empty/nil predicate identity behavior changed")
	}
	if All(textMatch, nil)(update) || Any(nil)(update) {
		t.Fatal("nil member did not fail closed")
	}

	called := false
	route := When(All(EventIs("message"), textMatch), func(context.Context, Update, *Bot) error {
		called = true
		return nil
	})
	matched, err := route(context.Background(), update, nil)
	if err != nil || !matched || !called {
		t.Fatalf("When route = %v, %v, called=%v", matched, err, called)
	}
}

func TestEventPayloadPredicatesDoNotReadSiblingEvents(t *testing.T) {
	var update Update
	payload := `{"message":{"message_id":9,"chat":{"id":7},"text":"sibling-only"},"callback_query":{"id":"cq-1","data":"callback-only"}}`
	if err := json.Unmarshal([]byte(payload), &update); err != nil {
		t.Fatal(err)
	}

	if EventFieldIs("callback_query", "text", "sibling-only")(update) {
		t.Fatal("callback_query field predicate matched message text from a sibling event")
	}
	if EventPayloadIs("callback_query", "sibling-only")(update) {
		t.Fatal("callback_query payload predicate matched message text from a sibling event")
	}
	if !EventFieldIs("callback_query", "data", "callback-only")(update) {
		t.Fatal("callback_query data did not match")
	}
	if !EventFieldIs("text", "text", "sibling-only")(update) {
		t.Fatal("text alias did not scope fields to the message event")
	}
	if !EventPayloadIs("callback_query", "callback-only")(update) {
		t.Fatal("callback_query payload did not match")
	}

	for _, route := range []Route{
		EventField("callback_query", "text", "sibling-only", func(context.Context, Update, *Bot) error { return nil }),
		EventPayload("callback_query", "sibling-only", func(context.Context, Update, *Bot) error { return nil }),
	} {
		matched, err := route(context.Background(), update, nil)
		if err != nil || matched {
			t.Fatalf("legacy event route matched sibling data: matched=%v err=%v", matched, err)
		}
	}
}

func TestCompoundRouteCanCombineTextAndEventPayload(t *testing.T) {
	textRegex, err := TextRegexMatch(`^hello`)
	if err != nil {
		t.Fatal(err)
	}
	var update Update
	if err := json.Unmarshal([]byte(`{"callback_query":{"id":"id-1","data":"ok"}}`), &update); err != nil {
		t.Fatal(err)
	}
	if All(textRegex, EventPayloadIs("callback_query", "ok"))(update) {
		t.Fatal("compound predicate matched when text predicate failed")
	}
	if !Any(textRegex, EventPayloadIs("callback_query", "ok"))(update) {
		t.Fatal("compound predicate failed despite matching callback payload")
	}
}
