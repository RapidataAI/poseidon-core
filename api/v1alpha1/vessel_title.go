package v1alpha1

import "strings"

// DisplayTitle is the one-line label for a vessel: its generated or hand-set
// summary, else the opening prompt's text until the title pass lands, else its
// name.
func (v *Vessel) DisplayTitle() string {
	if s := oneLine(v.Status.Summary); s != "" {
		return s
	}
	if s := oneLine(v.Spec.Prompt); s != "" {
		return s
	}
	return v.Name
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
