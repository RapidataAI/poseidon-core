package splits

import "testing"

func TestProposedSubtaskBootPrompt(t *testing.T) {
	cases := []struct {
		name string
		sub  ProposedSubtask
		want string
	}{
		{
			name: "seed with repo is prefixed",
			sub:  ProposedSubtask{Repo: "example-org/example-infra", Goal: "grant role", SeedPrompt: "do the thing"},
			want: "Work in the example-org/example-infra repository.\n\ndo the thing",
		},
		{
			name: "falls back to goal when seed empty",
			sub:  ProposedSubtask{Repo: "example-org/example-infra", Goal: "grant role"},
			want: "Work in the example-org/example-infra repository.\n\ngrant role",
		},
		{
			name: "no repo means no prefix",
			sub:  ProposedSubtask{Goal: "grant role", SeedPrompt: "do the thing"},
			want: "do the thing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.sub.BootPrompt(); got != tc.want {
				t.Fatalf("BootPrompt() = %q, want %q", got, tc.want)
			}
		})
	}
}
