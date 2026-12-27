package runspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// AccessGrant is one provider-owned fine-grained access declaration approved with a run.
// Spec is canonical JSON covered by ApprovalHash; Meta is advisory propose-time data and never hashed.
type AccessGrant struct {
	Kind string          `json:"kind"`
	Spec json.RawMessage `json:"spec"`
	Meta json.RawMessage `json:"meta,omitempty"`
}

var grantKindPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,63}$`)

// ValidateGrantKind enforces the allowed character set and length for an AccessGrant kind.
func ValidateGrantKind(kind string) error {
	if !grantKindPattern.MatchString(kind) {
		return fmt.Errorf("invalid access grant kind %q", kind)
	}
	return nil
}

// MarshalNoEscape encodes v as compact JSON without HTML-escaping <, >, or &, trimming the trailing newline.
func MarshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := EncodeNoEscape(&buf, v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// EncodeNoEscape writes v to w as JSON without HTML-escaping <, >, or &.
func EncodeNoEscape(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// CanonicalJSON validates raw and emits deterministic, idempotent UTF-8 byte-order canonical JSON.
// Rejects invalid UTF-8, NUL bytes, duplicate object keys, trailing tokens, and depth > MaxAccessGrantDepth.
func CanonicalJSON(raw json.RawMessage) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("JSON is not valid UTF-8")
	}
	if err := checkNoLoneSurrogates(raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("JSON value is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := writeCanonicalValue(dec, &buf, 0); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON data")
	}
	return buf.Bytes(), nil
}

func writeCanonicalValue(dec *json.Decoder, out *bytes.Buffer, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return writeCanonicalToken(dec, tok, out, depth)
}

func writeCanonicalToken(dec *json.Decoder, tok json.Token, out *bytes.Buffer, depth int) error {
	switch v := tok.(type) {
	case json.Delim:
		if depth >= MaxAccessGrantDepth {
			return fmt.Errorf("JSON nesting exceeds depth %d", MaxAccessGrantDepth)
		}
		switch v {
		case '{':
			return writeCanonicalObject(dec, out, depth+1)
		case '[':
			return writeCanonicalArray(dec, out, depth+1)
		default:
			return fmt.Errorf("unexpected JSON delimiter %q", v)
		}
	case string:
		return writeCanonicalString(v, out)
	case json.Number:
		norm, err := normalizeJSONNumber(string(v))
		if err != nil {
			return err
		}
		out.WriteString(norm)
		return nil
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
		return nil
	case nil:
		out.WriteString("null")
		return nil
	default:
		return fmt.Errorf("unsupported JSON token %T", tok)
	}
}

func writeCanonicalObject(dec *json.Decoder, out *bytes.Buffer, depth int) error {
	type kv struct {
		key string
		val []byte
	}
	seen := map[string]bool{}
	var entries []kv
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := ktok.(string)
		if !ok {
			return errors.New("JSON object key must be a string")
		}
		if strings.ContainsRune(key, 0) {
			return errors.New("JSON object key contains a NUL byte")
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON object key %q", key)
		}
		seen[key] = true
		var valBuf bytes.Buffer
		if err := writeCanonicalValue(dec, &valBuf, depth); err != nil {
			return err
		}
		entries = append(entries, kv{key: key, val: valBuf.Bytes()})
	}
	end, err := dec.Token()
	if err != nil {
		return err
	}
	if end != json.Delim('}') {
		return fmt.Errorf("expected '}', got %v", end)
	}
	slices.SortFunc(entries, func(a, b kv) int { return strings.Compare(a.key, b.key) })
	out.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			out.WriteByte(',')
		}
		if err := writeCanonicalString(e.key, out); err != nil {
			return err
		}
		out.WriteByte(':')
		out.Write(e.val)
	}
	out.WriteByte('}')
	return nil
}

func writeCanonicalArray(dec *json.Decoder, out *bytes.Buffer, depth int) error {
	out.WriteByte('[')
	first := true
	for dec.More() {
		if !first {
			out.WriteByte(',')
		}
		first = false
		if err := writeCanonicalValue(dec, out, depth); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil {
		return err
	}
	if end != json.Delim(']') {
		return fmt.Errorf("expected ']', got %v", end)
	}
	out.WriteByte(']')
	return nil
}

// checkNoLoneSurrogates rejects unpaired UTF-16 \uD800-\uDFFF escapes inside JSON strings
// so encoding/json never coerces them silently to U+FFFD.
func checkNoLoneSurrogates(raw []byte) error {
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inStr {
			if c == '"' {
				inStr = true
			}
			continue
		}
		if c == '"' {
			inStr = false
			continue
		}
		if c != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return nil
		}
		if raw[i] != 'u' || i+4 >= len(raw) {
			continue
		}
		code, ok := parseHex4(raw[i+1 : i+5])
		if !ok {
			continue
		}
		i += 4
		switch {
		case code >= 0xD800 && code <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return errors.New("JSON string contains an unpaired UTF-16 surrogate")
			}
			low, ok := parseHex4(raw[i+3 : i+7])
			if !ok || low < 0xDC00 || low > 0xDFFF {
				return errors.New("JSON string contains an unpaired UTF-16 surrogate")
			}
			i += 6
		case code >= 0xDC00 && code <= 0xDFFF:
			return errors.New("JSON string contains an unpaired UTF-16 surrogate")
		}
	}
	return nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= uint16(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}

const hexLower = "0123456789abcdef"

// writeCanonicalString writes a toolchain-independent canonical JSON string literal.
func writeCanonicalString(s string, out *bytes.Buffer) error {
	if strings.ContainsRune(s, 0) {
		return errors.New("JSON string contains a NUL byte")
	}
	if !utf8.ValidString(s) {
		return errors.New("JSON string is not valid UTF-8")
	}
	out.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				out.WriteString(`\u00`)
				out.WriteByte(hexLower[byte(r)>>4])
				out.WriteByte(hexLower[byte(r)&0x0f])
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return nil
}

const (
	maxNumberTokenLen = 256
	maxNumberDigits   = 100
	maxNumberExp      = 1000
	maxPlainDigits    = 20
	maxLeadingZeros   = 5
)

// normalizeJSONNumber losslessly normalizes a JSON number token; limits apply to normalized
// components so the output is guaranteed closed and idempotent under re-parsing.
func normalizeJSONNumber(raw string) (string, error) {
	if len(raw) == 0 || len(raw) > maxNumberTokenLen {
		return "", fmt.Errorf("JSON number token length %d exceeds limit %d", len(raw), maxNumberTokenLen)
	}
	s := raw
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	mant, expPart := s, ""
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mant, expPart = s[:idx], s[idx+1:]
	}
	var parsedExp int64
	if expPart != "" {
		var err error
		parsedExp, err = strconv.ParseInt(expPart, 10, 64)
		if err != nil {
			return "", fmt.Errorf("JSON number exponent %q out of range", expPart)
		}
	}
	intPart, fracPart, _ := strings.Cut(mant, ".")
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return "0", nil
	}
	trimmed := strings.TrimRight(digits, "0")
	trailingZeros := int64(len(digits) - len(trimmed))
	digits = trimmed
	if len(digits) > maxNumberDigits {
		return "", fmt.Errorf("JSON number has %d significant digits (max %d)", len(digits), maxNumberDigits)
	}
	exp := parsedExp - int64(len(fracPart)) + trailingZeros
	sciExp := exp + int64(len(digits)-1)
	if sciExp < -maxNumberExp || sciExp > maxNumberExp {
		return "", fmt.Errorf("JSON number exponent %d out of range [%d, %d]", sciExp, -maxNumberExp, maxNumberExp)
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	switch {
	case exp >= 0 && int64(len(digits))+exp <= maxPlainDigits:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", int(exp)))
	case exp < 0 && -exp < int64(len(digits)) && len(digits) <= maxPlainDigits:
		dot := len(digits) + int(exp)
		b.WriteString(digits[:dot])
		b.WriteByte('.')
		b.WriteString(digits[dot:])
	case exp < 0 && -exp >= int64(len(digits)) && int(-exp)-len(digits) <= maxLeadingZeros && int(-exp) <= maxPlainDigits:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", int(-exp)-len(digits)))
		b.WriteString(digits)
	default:
		b.WriteByte(digits[0])
		if len(digits) > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('e')
		b.WriteString(strconv.FormatInt(sciExp, 10))
	}
	return b.String(), nil
}

// CanonicalizeGrant validates Kind, canonicalizes Spec, and strips Meta.
func CanonicalizeGrant(g AccessGrant) (AccessGrant, error) {
	if err := ValidateGrantKind(g.Kind); err != nil {
		return AccessGrant{}, err
	}
	spec, err := CanonicalJSON(g.Spec)
	if err != nil {
		return AccessGrant{}, fmt.Errorf("access grant %q spec: %w", g.Kind, err)
	}
	return AccessGrant{Kind: g.Kind, Spec: spec}, nil
}

// CheckAccessGrantsSize enforces count and total Kind+Spec byte limits.
func CheckAccessGrantsSize(grants []AccessGrant) error {
	if len(grants) > MaxAccessGrants {
		return fmt.Errorf("too many access grants (%d); the cap is %d", len(grants), MaxAccessGrants)
	}
	total := 0
	for _, g := range grants {
		total += len(g.Kind) + len(g.Spec)
	}
	if total > MaxAccessGrantBytes {
		return fmt.Errorf("access grants are %d bytes; the cap is %d", total, MaxAccessGrantBytes)
	}
	return nil
}

// ApprovalHash computes the grant's content address over script, args, and canonical AccessGrants.
// Stored Spec bytes must already equal CanonicalJSON(Spec); Meta is never hashed.
func ApprovalHash(script string, args []string, grants []AccessGrant) (string, error) {
	base := Hash(script, args)
	if len(grants) == 0 {
		return base, nil
	}
	items := make([]string, 0, len(grants))
	for _, g := range grants {
		if err := ValidateGrantKind(g.Kind); err != nil {
			return "", err
		}
		canon, err := CanonicalJSON(g.Spec)
		if err != nil {
			return "", fmt.Errorf("access grant %q spec: %w", g.Kind, err)
		}
		if !bytes.Equal(g.Spec, canon) {
			return "", fmt.Errorf("access grant %q spec is not canonical JSON", g.Kind)
		}
		kindBytes, err := MarshalNoEscape(g.Kind)
		if err != nil {
			return "", err
		}
		var item bytes.Buffer
		item.WriteString(`{"kind":`)
		item.Write(kindBytes)
		item.WriteString(`,"spec":`)
		item.Write(canon)
		item.WriteByte('}')
		items = append(items, item.String())
	}
	slices.Sort(items)
	h := sha256.New()
	h.Write([]byte(base))
	h.Write([]byte("\ngrants\n["))
	for i, item := range items {
		if i > 0 {
			h.Write([]byte{','})
		}
		h.Write([]byte(item))
	}
	h.Write([]byte{']'})
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyClaimHash checks that claim's script, args, and declared grants match claim.SHA256.
func VerifyClaimHash(claim *ClaimResponse) error {
	if len(claim.AccessGrants) > 0 {
		if err := CheckAccessGrantsSize(claim.AccessGrants); err != nil {
			return err
		}
		for _, g := range claim.AccessGrants {
			if len(g.Meta) > 0 {
				return fmt.Errorf("access grant %q unexpectedly carries meta on claim", g.Kind)
			}
		}
		got, err := ApprovalHash(claim.Script, claim.Args, claim.AccessGrants)
		if err != nil {
			return err
		}
		if got != claim.SHA256 {
			return fmt.Errorf("hash %s does not match the approved %s", got, claim.SHA256)
		}
		return nil
	}
	if got := Hash(claim.Script, claim.Args); got != claim.SHA256 {
		return fmt.Errorf("hash %s does not match the approved %s", got, claim.SHA256)
	}
	return nil
}
