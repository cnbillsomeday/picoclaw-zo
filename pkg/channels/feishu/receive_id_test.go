package feishu

import "testing"

func TestFeishuReceiveIDType(t *testing.T) {
	cases := map[string]string{
		"ou_9e148ab3b293522bda5060b76e088d64": "open_id",
		"on_58790e584e9082e7841dbc3ae9698715": "union_id",
		"oc_1234567890":                       "chat_id",
		"1396228334":                          "chat_id",
		"":                                    "chat_id",
	}
	for id, want := range cases {
		if got := feishuReceiveIDType(id); got != want {
			t.Fatalf("feishuReceiveIDType(%q) = %q, want %q", id, got, want)
		}
	}
}
