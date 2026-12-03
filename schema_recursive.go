package llgo

import (
	"fmt"
	"strings"
)

// validateRecursiveTelegramObject extends generated top-level types with checks
// for the common nested object unions whose shape depends on their discriminator.
func validateRecursiveTelegramObject(value any, typ, path string) error {
	if strings.Contains(typ, "MessageEntity") {
		return validateMessageEntities(value, path)
	}
	if strings.Contains(typ, "InlineQueryResult") {
		if strings.HasPrefix(typ, "Array of ") {
			items, ok := value.([]any)
			if !ok {
				return nil
			}
			for i, item := range items {
				if err := validateInlineResult(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
			return nil
		}
		return validateInlineResult(value, path)
	}
	if strings.Contains(typ, "InputMessageContent") {
		return validateInputMessageContent(value, path)
	}
	return nil
}

func validateMessageEntities(value any, path string) error {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	for i, raw := range items {
		p := fmt.Sprintf("%s[%d]", path, i)
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", p)
		}
		allowed := map[string]bool{"type": true, "offset": true, "length": true, "url": true, "user": true, "language": true, "custom_emoji_id": true, "unix_time": true, "date_time_format": true, "date_time_format_timezone": true, "date_time_format_omit_year": true, "date_time_format_omit_month": true, "date_time_format_omit_day": true, "date_time_format_omit_time": true}
		if err := rejectUnknownObjectFields(obj, p, allowed); err != nil {
			return err
		}
		for _, key := range []string{"type", "offset", "length"} {
			if _, ok := obj[key]; !ok {
				return fmt.Errorf("%s.%s is required", p, key)
			}
		}
	}
	return nil
}

type objectFieldRule struct {
	allowed  map[string]bool
	required []string
}

func validateObjectRule(obj map[string]any, path string, rule objectFieldRule) error {
	if err := rejectUnknownObjectFields(obj, path, rule.allowed); err != nil {
		return err
	}
	for _, key := range rule.required {
		if value, ok := obj[key]; !ok || value == nil {
			return fmt.Errorf("%s.%s is required", path, key)
		}
	}
	return nil
}

func validateInlineResult(value any, path string) error {
	obj, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", path)
	}
	typ, _ := obj["type"].(string)
	rule, ok := inlineVariantRules[typ]
	if !ok {
		return fmt.Errorf("%s.type must be a supported inline-query result type", path)
	}
	if err := validateObjectRule(obj, path, rule); err != nil {
		return err
	}
	if raw, ok := obj["caption_entities"]; ok {
		if err := validateMessageEntities(raw, path+".caption_entities"); err != nil {
			return err
		}
	}
	if raw, ok := obj["input_message_content"]; ok {
		if err := validateInputMessageContent(raw, path+".input_message_content"); err != nil {
			return err
		}
	}
	return nil
}

func validateInputMessageContent(value any, path string) error {
	obj, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", path)
	}
	// Alternatives without a discriminator are resolved by their required-field
	// signatures; the selected schema must be the only matching alternative.
	var selected objectFieldRule
	bestSpecificity := -1
	ambiguous := false
	for _, rule := range inputContentRules {
		match := true
		for _, key := range rule.required {
			if value, exists := obj[key]; !exists || value == nil {
				match = false
				break
			}
		}
		if match {
			if len(rule.required) > bestSpecificity {
				selected, bestSpecificity, ambiguous = rule, len(rule.required), false
			} else if len(rule.required) == bestSpecificity {
				ambiguous = true
			}
		}
	}
	if bestSpecificity < 0 {
		return fmt.Errorf("%s does not satisfy required fields of an InputMessageContent alternative", path)
	}
	if ambiguous {
		return fmt.Errorf("%s ambiguously matches multiple InputMessageContent alternatives", path)
	}
	return validateObjectRule(obj, path, selected)
}
