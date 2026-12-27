package chatstore

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestOptionalUUIDAndEncodeDecodeMsg(t *testing.T) {
	for _, bad := range []string{"", "not-a-uuid"} {
		if optionalUUID(bad).Valid {
			t.Fatalf("optionalUUID(%q) should be NULL", bad)
		}
	}
	for _, raw := range [][]byte{nil, []byte("not json"), []byte(`{"other":1}`)} {
		if got := decodeMsg(raw).Text; got != "" {
			t.Fatalf("decodeMsg(%q).Text = %q, want empty", raw, got)
		}
	}
	encText, err := json.Marshal(msgContent{Text: "just text"})
	if err != nil || string(encText) != `{"text":"just text"}` {
		t.Fatalf("text-only shape = %s, %v", encText, err)
	}
	for _, tc := range []struct {
		name string
		want msgContent
	}{
		{"images", msgContent{Text: "hi", Images: []MsgImage{{ID: "a1", Filename: "x.png", Mime: "image/png"}}}},
		{"usage", msgContent{Text: "done", Usage: &MsgUsage{Input: 1000, Output: 200, CacheRead: 50000, CacheCreation: 300}}},
		{"child relay", msgContent{Text: "bump", Origin: OriginChild, Sender: "node-ab12"}},
		{"stakeholder relay", msgContent{Text: "use 3", Origin: OriginExternal, Sender: "Jan Muster", SenderEmail: "jan@example.com"}},
		{"action", msgContent{Text: "Published", Origin: OriginAction, Action: &MsgAction{Kind: ActionPackPublish, Pack: "team/x", Rev: 4}}},
	} {
		enc, err := json.Marshal(tc.want)
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.name, err)
		}
		if got := decodeMsg(enc); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
