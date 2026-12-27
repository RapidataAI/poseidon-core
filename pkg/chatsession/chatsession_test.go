package chatsession

import "testing"

func TestIsConversation(t *testing.T) {
	cases := []struct {
		name        string
		annotations map[string]string
		want        bool
	}{
		{"external chat thread", map[string]string{ChatSpaceAnnotation: "spaces/AAAA"}, true},
		{"dashboard chat", map[string]string{ChatSpaceAnnotation: DashboardChatSpace}, true},
		{"webhook / cli vessel", map[string]string{"poseidon.codes/chat-thread": ""}, false},
		{"empty annotation value is not a chat", map[string]string{ChatSpaceAnnotation: ""}, false},
		{"no annotations", nil, false},
	}
	for _, c := range cases {
		if got := IsConversation(c.annotations); got != c.want {
			t.Errorf("%s: IsConversation = %v, want %v", c.name, got, c.want)
		}
	}
}
