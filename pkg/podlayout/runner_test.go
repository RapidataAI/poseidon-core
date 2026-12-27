package podlayout

import (
	"strings"
	"testing"
)

func TestParseOrgCACertKeys(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{raw: "", want: ""},
		{raw: " POSEIDON_CA_CERT_PROD , POSEIDON_CA_CERT_TEST,", want: "POSEIDON_CA_CERT_PROD,POSEIDON_CA_CERT_TEST"},
		{raw: "POSEIDON_CA_CERT_PROD,MONGODB_URI", want: "POSEIDON_CA_CERT_PROD", wantErr: true},
		{raw: "POSEIDON_CA_CERT_", want: "", wantErr: true},
		{raw: "../POSEIDON_CA_CERT_X", want: "", wantErr: true},
	}
	for _, tc := range cases {
		got, err := ParseOrgCACertKeys(tc.raw)
		if strings.Join(got, ",") != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("ParseOrgCACertKeys(%q) = %v, %v; want %q, err=%v", tc.raw, got, err, tc.want, tc.wantErr)
		}
	}
}
