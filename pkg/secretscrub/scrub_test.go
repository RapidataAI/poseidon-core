package secretscrub

import (
	"strings"
	"testing"
)

// fakeMongoPassword stands in for the real one everywhere below. Every fixture
// in this file is synthetic: a test that needs a live credential to be
// meaningful is a test that puts one in the repository.
const fakeMongoPassword = "hunter2SwordfishXY"

func TestTextRedactsSecrets(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantOut []string // substrings that must survive scrubbing
	}{
		{
			name: "mongodb+srv uri keeps user and host",
			in:   "mongodb+srv://poseidon:" + fakeMongoPassword + "@prod-0.abcde.mongodb.net/admin?appName=poseidon",
			want: "mongodb+srv://poseidon:" + Marker + "@prod-0.abcde.mongodb.net/admin?appName=poseidon",
		},
		{
			name: "postgres uri",
			in:   "postgres://poseidon:s3cr3t@db.internal:5432/identity",
			want: "postgres://poseidon:" + Marker + "@db.internal:5432/identity",
		},
		{
			name: "postgresql uri",
			in:   "postgresql://u:p@h/db",
			want: "postgresql://u:" + Marker + "@h/db",
		},
		{
			name: "redis uri",
			in:   "redis://default:abc123@redis.acme.svc:6379",
			want: "redis://default:" + Marker + "@redis.acme.svc:6379",
		},
		{
			name: "amqp uri",
			in:   "amqp://rabbit:letmein@rabbitmq:5672/%2f",
			want: "amqp://rabbit:" + Marker + "@rabbitmq:5672/%2f",
		},
		{
			name: "generic scheme with inline credentials",
			in:   "clickhouse://poseidon:zzz@abc123.clickhouse.cloud:9440",
			want: "clickhouse://poseidon:" + Marker + "@abc123.clickhouse.cloud:9440",
		},
		{
			name: "url without a password is left alone",
			in:   "https://github.com/example-org/poseidon/pull/1",
			want: "https://github.com/example-org/poseidon/pull/1",
		},
		{
			name: "ssh remote is left alone",
			in:   "git@github.com:example-org/poseidon.git",
			want: "git@github.com:example-org/poseidon.git",
		},
		{
			name: "github classic token",
			in:   "cloned with " + "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5",
			want: "cloned with ghp_" + Marker,
		},
		{
			name: "github oauth/app/user tokens",
			in:   "gho_" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa " + "ghs_" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb " + "ghu_" + "cccccccccccccccccccccccccccccc",
			want: "gho_" + Marker + " ghs_" + Marker + " ghu_" + Marker,
		},
		{
			name: "github fine-grained pat",
			in:   "GH_TOKEN " + "github_pat_" + "11ABCDEFG0aaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			want: "GH_TOKEN github_pat_" + Marker,
		},
		{
			name: "aws access key id",
			in:   "key " + "AKIA" + "IOSFODNN7EXAMPLE used",
			want: "key AKIA" + Marker + " used",
		},
		{
			name: "aws secret access key assignment",
			in:   "aws_secret_access_key=" + "wJalrXUtnFEMI/K7MDENG/" + "bPxRfiCYEXAMPLEKEY",
			want: "aws_secret_access_key=" + Marker,
		},
		{
			name: "authorization bearer header keeps the scheme",
			in:   `curl -H "Authorization: Bearer ` + "sk-ant-" + `oat01-abc123def456" https://api.example.com`,
			want: `curl -H "Authorization: Bearer ` + Marker + `" https://api.example.com`,
		},
		{
			name: "authorization header in json",
			in:   `{"Authorization": "Bearer abcdef123456"}`,
			want: `{"Authorization": "Bearer ` + Marker + `"}`,
		},
		{
			name: "jwt anywhere",
			in:   "id_token " + "eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiIxIn0." + "dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk",
			want: "id_token " + Marker,
		},
		{
			name: "pem private key block",
			in:   "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEA\nabc\n-----END RSA " + "PRIVATE KEY-----",
			want: "-----BEGIN RSA " + "PRIVATE KEY-----" + Marker + "-----END RSA " + "PRIVATE KEY-----",
		},
		{
			name: "secret-named assignments",
			in:   "SENTRY_AUTH_TOKEN=abc123 CLIENT_SECRET=shh DB_PASSWORD=p4ss ARGOS_TOKEN: tok_1",
			want: "SENTRY_AUTH_TOKEN=" + Marker + " CLIENT_SECRET=" + Marker +
				" DB_PASSWORD=" + Marker + " ARGOS_TOKEN: " + Marker,
		},
		{
			name: "quoted assignment keeps the closing quote",
			in:   `{"password": "hunter2"}`,
			want: `{"password": "` + Marker + `"}`,
		},
		{
			name: "words that merely look secret-adjacent are left alone",
			in:   "the monkey: banana and the key: value stayed",
			want: "the monkey: banana and the key: value stayed",
		},
		{
			name: "ordinary prose is untouched",
			in:   "Fixed the order lookup so MONGODB_URI is read from the vessel secret.",
			want: "Fixed the order lookup so MONGODB_URI is read from the vessel secret.",
		},
		{
			// The realistic leak: an agent echoing its own environment while
			// debugging, whose output is then summarised into a title.
			name: "env echo",
			in:   "OPENROUTER_API_KEY=" + "sk-or-v1-" + "0123456789abcdef0123456789abcdef",
			want: "OPENROUTER_API_KEY=" + Marker,
		},
		{
			// Bare in prose, with no variable name to key on — the prefix has to
			// carry the redaction on its own.
			name: "bare in prose",
			in:   "the shared key is " + "sk-or-v1-" + "0123456789abcdef0123456789abcdef, use it",
			want: "the shared key is sk-or-v1-" + Marker + ", use it",
		},
		{
			name: "bare replicate token",
			in:   "used " + "r8_" + "0123456789abcdefABCDEF0123456789abcde for the run",
			want: "used r8_" + Marker + " for the run",
		},
		{
			name: "fal key env echo",
			in:   "FAL_KEY=" + "0a1b2c3d-1111-2222-3333-444455556666:" + "0123456789abcdef",
			want: "FAL_KEY=" + Marker,
		},
		{
			name: "anthropic key in prose",
			in:   "key " + "sk-ant-" + "api03-abcdefghijklmnopqrstuvwx",
			want: "key sk-ant-api03-" + Marker,
		},
		{
			name: "openai project key in prose",
			in:   "key " + "sk-proj-" + "abcdefghijklmnopqrstuvwx",
			want: "key sk-proj-" + Marker,
		},
		{
			name: "stripe live key in prose",
			in:   "key " + "sk_live_" + "0123456789abcdefABCDEF",
			want: "key sk_live_" + Marker,
		},
		{
			name: "slack token in prose",
			in:   "tok " + "xoxb-" + "1234567890-abcdef",
			want: "tok xoxb-" + Marker,
		},
		{
			name: "google api key in prose",
			in:   "key " + "AIza" + "SyA0123456789abcdefghijklmnopqrstu-",
			want: "key AIza" + Marker,
		},
		{
			name: "google oauth access token in prose",
			in:   "token " + "ya29." + "a0AfH6SMCx0123456789abcdef_GHIJ-klmnop used",
			want: "token ya29." + Marker + " used",
		},
		{
			name: "huggingface token in prose",
			in:   "tok " + "hf_" + "abcdefghijklmnopqrstuvwxyz",
			want: "tok hf_" + Marker,
		},
		{
			// Both Langfuse halves are deployment-wide, so a bare one must redact without a name.
			name: "bare langfuse keys",
			in:   "keys are " + "sk-lf-" + "0123456789abcdef0123456789abcdef and " + "pk-lf-" + "0123456789abcdef0123456789abcdef",
			want: "keys are sk-lf-" + Marker + " and pk-lf-" + Marker,
		},
		{
			name: "marker survives a second pass",
			in:   "mongodb://u:" + Marker + "@h",
			want: "mongodb://u:" + Marker + "@h",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Text(tc.in)
			if got != tc.want {
				t.Errorf("Text() =\n  %q\nwant\n  %q", got, tc.want)
			}
		})
	}
}

// The leaked row carried the same variable in both the `NAME: value` and
// `NAME=value` forms. A scrubber that only understood one of them would have
// caught half the leak and read as a pass.
func TestTextCatchesBothAssignmentForms(t *testing.T) {
	uri := "mongodb+srv://poseidon:" + fakeMongoPassword + "@prod-0.abcde.mongodb.net/admin"
	in := "MONGODB_URI: " + uri + "\nPWD: /home/agent\nMONGODB_URI=" + uri

	got := Text(in)

	if strings.Contains(got, fakeMongoPassword) {
		t.Fatalf("password survived scrubbing: %q", got)
	}
	if n := strings.Count(got, Marker); n != 2 {
		t.Errorf("got %d redactions, want 2 (one per assignment form): %q", n, got)
	}
	for _, keep := range []string{"MONGODB_URI: ", "MONGODB_URI=", "poseidon:", "prod-0.abcde.mongodb.net", "PWD: /home/agent"} {
		if !strings.Contains(got, keep) {
			t.Errorf("scrubbing dropped %q, which is context a reader needs: %q", keep, got)
		}
	}
}
