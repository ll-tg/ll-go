package llgo

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// normalizeTelegramRequestBody rewrites the documented KeyboardButton alias
// only at the outbound JSON boundary, preserving native caller values.
func normalizeTelegramRequestBody(body []byte) ([]byte, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := normalizeTelegramValue(value, false); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
func normalizeTelegramValue(v any, keyboardButton bool) error {
	switch x := v.(type) {
	case []any:
		for _, child := range x {
			if err := normalizeTelegramValue(child, false); err != nil {
				return err
			}
		}
	case map[string]any:
		typeName, _ := x["@type"].(string)
		isButton := keyboardButton || typeName == "KeyboardButton" ||
			(x["text"] != nil && (x["request_user"] != nil || x["request_users"] != nil || x["request_chat"] != nil || x["request_contact"] != nil || x["request_location"] != nil || x["request_poll"] != nil || x["web_app"] != nil))
		if isButton {
			legacy, hasLegacy := x["request_user"]
			_, hasCanonical := x["request_users"]
			if hasLegacy && hasCanonical {
				return fmt.Errorf("KeyboardButton specifies both request_user and request_users")
			}
			if hasLegacy {
				x["request_users"] = legacy
				delete(x, "request_user")
			}
			if legacyObj, ok := x["request_users"].(map[string]any); ok {
				if legacyType, ok := legacyObj["@type"].(string); ok && legacyType == "KeyboardButtonRequestUser" {
					legacyObj["@type"] = "KeyboardButtonRequestUsers"
				}
			}
		}
		for _, child := range x {
			if err := normalizeTelegramValue(child, false); err != nil {
				return err
			}
		}
	}
	return nil
}
