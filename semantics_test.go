package llgo

import "testing"

func TestValidateMethodParamsRejectsWrongTextAndArrayTypes(t *testing.T) {
	cases := []struct {
		name   string
		method string
		params map[string]any
	}{
		{"text is not string", "sendMessage", map[string]any{"text": 42}},
		{"media is not array", "sendMediaGroup", map[string]any{"media": "not-an-array"}},
		{"poll options is not array", "sendPoll", map[string]any{"options": "Yes,No"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateMethodParams(tc.method, tc.params); err == nil {
				t.Fatalf("ValidateMethodParams(%q, %#v) unexpectedly succeeded", tc.method, tc.params)
			}
		})
	}
}
