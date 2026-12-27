package v1alpha1

import "testing"

func TestDisplayTitle(t *testing.T) {
	for _, tc := range []struct {
		name, summary, prompt, want string
	}{
		{"summary wins", "Fix login redirect", "please fix\nthe login", "Fix login redirect"},
		{"prompt until titled", "", "  please fix\n\tthe login  ", "please fix the login"},
		{"blank summary falls through", " \n ", "fix it", "fix it"},
		{"name last", "", "", "session-abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &Vessel{}
			v.Name = "session-abc"
			v.Status.Summary = tc.summary
			v.Spec.Prompt = tc.prompt
			if got := v.DisplayTitle(); got != tc.want {
				t.Fatalf("DisplayTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}
