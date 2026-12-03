package llgo

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// UpdatePredicate matches an update without performing a handler action.
// Predicates can be composed with All, Any, and Not, then attached to a
// handler with When.
type UpdatePredicate func(Update) bool

// When turns a predicate into a Router route. A nil predicate or handler
// produces a route that never matches.
func When(predicate UpdatePredicate, handler Handler) Route {
	if predicate == nil || handler == nil {
		return func(_ context.Context, _ Update, _ *Bot) (bool, error) { return false, nil }
	}
	return routeHandler(handler, predicate)
}

// All matches only when every predicate matches. An empty set matches all
// updates; a nil predicate makes the conjunction false.
func All(predicates ...UpdatePredicate) UpdatePredicate {
	return func(update Update) bool {
		for _, predicate := range predicates {
			if predicate == nil || !predicate(update) {
				return false
			}
		}
		return true
	}
}

// Any matches when at least one non-nil predicate matches. An empty set
// matches no updates.
func Any(predicates ...UpdatePredicate) UpdatePredicate {
	return func(update Update) bool {
		for _, predicate := range predicates {
			if predicate != nil && predicate(update) {
				return true
			}
		}
		return false
	}
}

// Not negates a predicate. A nil predicate matches nothing.
func Not(predicate UpdatePredicate) UpdatePredicate {
	return func(update Update) bool { return predicate != nil && !predicate(update) }
}

// TextEquals matches the complete text of an ordinary, non-command message.
func TextEquals(value string) UpdatePredicate {
	return func(update Update) bool {
		return update.Message != nil && update.Message.Text == value && !strings.HasPrefix(update.Message.Text, "/")
	}
}

// CommandEquals matches a complete slash-command message. Command arguments
// and bot-name suffixes are not included in this exact comparison.
func CommandEquals(name string) UpdatePredicate {
	name = strings.TrimPrefix(strings.TrimSpace(name), "/")
	return func(update Update) bool {
		return update.Message != nil && update.Message.Text == "/"+name
	}
}

// EventIs matches a named update event, including supported event aliases.
func EventIs(name string) UpdatePredicate {
	name = strings.ToLower(strings.TrimSpace(name))
	return func(update Update) bool { return eventPresent(name, update) }
}

// EventFieldIs matches an extracted scalar field from the named event only.
func EventFieldIs(event, field, value string) UpdatePredicate {
	event = normalizeEventName(event)
	return func(update Update) bool {
		if !eventPresent(event, update) {
			return false
		}
		return eventScopedPayloadFields(update, event)[field] == value
	}
}

// EventPayloadIs matches an extracted scalar value from the named event only.
func EventPayloadIs(event, value string) UpdatePredicate {
	event = normalizeEventName(event)
	return func(update Update) bool {
		if !eventPresent(event, update) {
			return false
		}
		for _, fieldValue := range eventScopedPayloadFields(update, event) {
			if fieldValue == value {
				return true
			}
		}
		return false
	}
}

// TextRegexMatch compiles a Go regular expression once and matches it against
// ordinary message text. regexp.MatchString's unanchored search semantics
// apply unless the supplied expression is anchored.
func TextRegexMatch(expression string) (UpdatePredicate, error) {
	compiled, err := regexp.Compile(expression)
	if err != nil {
		return nil, err
	}
	return func(update Update) bool {
		return update.Message != nil && update.Message.Text != "" &&
			!strings.HasPrefix(update.Message.Text, "/") && compiled.MatchString(update.Message.Text)
	}, nil
}

// TextGlobMatch validates a Go path-style glob and matches it against the
// complete ordinary message text. The glob follows path.Match semantics:
// '*' and '?' do not cross slash separators, and character classes are
// supported.
func TextGlobMatch(pattern string) (UpdatePredicate, error) {
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, err
	}
	return func(update Update) bool {
		if update.Message == nil || update.Message.Text == "" || strings.HasPrefix(update.Message.Text, "/") {
			return false
		}
		matched, err := path.Match(pattern, update.Message.Text)
		return err == nil && matched
	}, nil
}

// TextRegex constructs a route for ordinary message text matching a Go
// regular expression. Matching uses regexp.MatchString search semantics.
func TextRegex(expression string, handler Handler) (Route, error) {
	predicate, err := TextRegexMatch(expression)
	if err != nil {
		return nil, err
	}
	return When(predicate, handler), nil
}

// TextGlob constructs a route for ordinary message text matching a Go
// path-style glob; see TextGlobMatch for wildcard and separator semantics.
func TextGlob(pattern string, handler Handler) (Route, error) {
	predicate, err := TextGlobMatch(pattern)
	if err != nil {
		return nil, err
	}
	return When(predicate, handler), nil
}

func normalizeEventName(event string) string {
	event = strings.ToLower(strings.TrimSpace(event))
	switch event {
	case "text":
		return "message"
	case "callbackquery":
		return "callback_query"
	case "inlinequery":
		return "inline_query"
	default:
		return event
	}
}

// eventScopedPayloadFields runs the established bounded scalar extractor on a
// one-event view of the update, preventing values on sibling events from
// satisfying an event-specific predicate.
func eventScopedPayloadFields(update Update, event string) map[string]string {
	payload, err := json.Marshal(update)
	if err != nil {
		return nil
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(payload, &root) != nil {
		return nil
	}
	eventPayload, ok := root[event]
	if !ok {
		return nil
	}
	scoped, err := json.Marshal(map[string]json.RawMessage{event: eventPayload})
	if err != nil {
		return nil
	}
	fields, err := PayloadFields(scoped)
	if err != nil {
		return nil
	}
	return fields
}
