// Package secretscrub redacts credential-shaped substrings from agent-authored
// text before the gateway stores or logs it.
//
// The threat model is a well-behaved agent, not a bug. Poseidon vessels print
// their own environment while debugging all the time, and anything derived from
// that output — a vessel title, a summary — is shipped onward verbatim into
// gateway logs, the Vessel status, and every dashboard surface. So agent output
// is untrusted for secrets in the same way user input is untrusted for
// injection, and the platform has to be robust to it rather than relying on no
// agent ever echoing a connection string.
//
// Redaction is substring-level on purpose. Replacing a whole line would throw
// away content that is genuinely useful, so
// `mongodb+srv://poseidon:***REDACTED***@host/db` keeps the user and host a
// reader needs while losing only the secret.
package secretscrub

import "regexp"

// Marker replaces every redacted secret. Deliberately noisy: a reader hitting
// one in a log should immediately know something was removed rather than
// wonder whether the value was empty.
const Marker = "***REDACTED***"

// secretValue is the character class a redactable value is built from. The
// exclusions are the terminators that matter in the places this runs:
// whitespace and quotes end a shell or JSON assignment, a backtick ends a
// markdown code span, and a backslash ends the value in JSON-escaped text —
// without that last one a value would run straight through a literal `\n` and
// swallow the rest of the document.
const secretValue = `[^\s"'\x60\\]+`

// secretName matches an identifier whose *name* implies its value is a secret.
// A bare `KEY` or `AUTH` is too common in prose to redact on, so those only
// count with a separator in front (`AWS_SECRET_ACCESS_KEY`, `api.key`); the
// unambiguous words stand alone.
const secretName = `[A-Za-z0-9_.\-]*` +
	`(?:TOKEN|SECRET|PASSWORD|PASSWD|PASSPHRASE|CREDENTIALS?|APIKEY|[_.\-]KEYS?)` +
	`[A-Za-z0-9_.\-]*`

// assign matches the separator between a name and its value in both the
// `NAME=value` and `NAME: value` forms, with optional quoting on either side.
// Both forms matter: the leak that motivated this package contained the same
// variable in both, so covering one would have caught half of it.
const assign = `["']?\s*[:=]\s*["']?`

type rule struct {
	re   *regexp.Regexp
	repl string
}

// rules run in order. PEM blocks go first because they span lines and the
// narrower rules would otherwise chew on their base64 body; URIs go before the
// name-based rule so `MONGODB_URI=...` keeps its host instead of vanishing
// wholesale.
var rules = []rule{
	{
		re: regexp.MustCompile(
			`(?s)-----BEGIN ([A-Z0-9 ]*)PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`,
		),
		repl: "-----BEGIN ${1}PRIVATE KEY-----" + Marker + "-----END ${1}PRIVATE KEY-----",
	},
	{
		// scheme://user:password@host — mongodb, mongodb+srv, postgres,
		// postgresql, redis, amqp and anything else shaped like it.
		re:   regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*)://([^\s:/@"'\\]+):([^\s/@"'\\]+)@`),
		repl: "${1}://${2}:" + Marker + "@",
	},
	{
		re:   regexp.MustCompile(`\b(gh[pousr])_[A-Za-z0-9]{16,}`),
		repl: "${1}_" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(github_pat)_[A-Za-z0-9_]{20,}`),
		repl: "${1}_" + Marker,
	},
	{
		// OpenRouter keys are self-identifying, and are the one model credential
		// that can be SHARED across the deployment — so a single echo of one in
		// a PR body or a chat summary exposes every session's billing
		// account at once, not just the author's.
		re:   regexp.MustCompile(`\b(sk-or-v[0-9]+)-[A-Za-z0-9\-_]{16,}`),
		repl: "${1}-" + Marker,
	},
	{
		// Langfuse keys are self-identifying.
		re:   regexp.MustCompile(`\b(sk-lf|pk-lf)-[A-Za-z0-9\-_]{16,}`),
		repl: "${1}-" + Marker,
	},
	{
		// Replicate tokens are self-identifying and deployment-wide: one echoed
		// r8_ spends the whole team's monthly cap.
		re:   regexp.MustCompile(`\b(r8)_[A-Za-z0-9]{20,}`),
		repl: "${1}_" + Marker,
	},
	{
		// AWS access key ids are self-identifying; the matching secret key is
		// caught by the name-based rule below.
		re:   regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
		repl: "${1}" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9\-]+?)-[A-Za-z0-9\-_]{16,}`),
		repl: "${1}-" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(sk-proj)-[A-Za-z0-9\-_]{20,}`),
		repl: "${1}-" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b([sr]k_live)_[A-Za-z0-9]{16,}`),
		repl: "${1}_" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(xox[baprs])-[A-Za-z0-9\-]{10,}`),
		repl: "${1}-" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(AIza)[0-9A-Za-z\-_]{35}`),
		repl: "${1}" + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(ya29)\.[A-Za-z0-9\-_]{20,}`),
		repl: "${1}." + Marker,
	},
	{
		re:   regexp.MustCompile(`\b(hf)_[A-Za-z0-9]{20,}\b`),
		repl: "${1}_" + Marker,
	},
	{
		// JWTs carry claims about the bearer even when the signature is stale.
		re:   regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`),
		repl: Marker,
	},
	{
		// Authorization: Bearer <token>, and the same header quoted inside JSON
		// or a curl invocation. The scheme is kept so the line still reads.
		re:   regexp.MustCompile(`(?i)\b(authorization` + assign + `)([A-Za-z]+\s+)?` + secretValue),
		repl: "${1}${2}" + Marker,
	},
	{
		re:   regexp.MustCompile(`(?i)\b(` + secretName + assign + `)` + secretValue),
		repl: "${1}" + Marker,
	},
}

// Text returns s with every credential-shaped substring replaced by Marker.
// Surrounding text is untouched, and the result is safe to feed back in — the
// marker matches none of the rules.
func Text(s string) string {
	if s == "" {
		return s
	}
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}
