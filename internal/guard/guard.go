// Package guard rejects credential-shaped content before it reaches storage.
package guard

import (
	"errors"
	"regexp"
)

// linePrefix matches the quote or comment markers that may start a PEM line:
// ">", "#", "//" or "*", each optionally followed by spaces and repeatable
// ("> > "). It matches empty for an unprefixed line.
const linePrefix = `(?:[ \t]*(?:[>#*]|//)[ \t]*)*`

var patterns = []struct {
	name string
	re   *regexp.Regexp
	// confirm, when set, decides per match whether the match is a real
	// secret: the pattern refuses only when confirm reports true for at
	// least one match. It receives the last capture group of the match, or
	// the whole match when the regex has no groups.
	confirm func(string) bool
}{
	// OpenAI API-key prefixes are lowercase. Keeping the match case-sensitive
	// avoids treating ordinary uppercase SK-* identifiers as credentials.
	{name: "openai_key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9]{20,}\b`)},
	{name: "anthropic_key", re: regexp.MustCompile(`\bsk-ant-(?:api03-)?[A-Za-z0-9]{20,}\b`)},
	{name: "github_token", re: regexp.MustCompile(`\bghp_[A-Za-z0-9]{36}\b`)},
	{name: "slack_token", re: regexp.MustCompile(`\bxoxb-[0-9]{10,13}-[0-9]{10,13}-[A-Za-z0-9]{20,}\b`)},
	{name: "aws_access_key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	// A PEM private key: the BEGIN line followed by base64 body. The header
	// alone (for example a detector's own regex source in a review brief,
	// pacelever#55) is not key material. Legacy encrypted PEM keeps its
	// Proc-Type/DEK-Info header lines before the body and still matches, as
	// does an OpenPGP armored PRIVATE KEY BLOCK (Version/Comment lines) and a
	// JSON-escaped PEM (literal \\n separators, e.g. a cloud service-account
	// key's private_key value). The body needs 40 base64 alphabet characters;
	// '=' padding and line breaks do not count toward them. Every line may
	// carry a quote or comment prefix ("> ", "# ", "// ", " * ", repeated
	// like "> > "), so a key pasted into a comment or blockquote is still
	// key material (hk 3319).
	{name: "private_key", re: regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----(?:\s|\\[rn])+(?:` + linePrefix + `[A-Za-z-]+:[^\r\n\\]*(?:\r?\n|(?:\\r)?\\n))*(?:` + linePrefix + `(?:\s|\\[rn]))*` + linePrefix + `(?:[A-Za-z0-9+/](?:=|(?:\r?\n|\r|\\[rn])` + linePrefix + `)*){40,}`)},
	// A bearer token must carry a digit or an uppercase letter; a value of
	// only lowercase letters and . _ - is a placeholder like
	// "test-access-token-value", not a token (hk 7615).
	{name: "bearer_token", re: regexp.MustCompile(`(?i)\bBearer ([A-Za-z0-9._-]{20,})`), confirm: bearerValueLooksReal},
	{name: "token_assignment", re: regexp.MustCompile(`(?m)\b[A-Z_]*(?:TOKEN|SECRET|KEY)=[^\s]{12,}`)},
	{name: "github_fine_grained_token", re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{82}\b`)},
}

// bearerValueLooksReal reports whether a value captured after "Bearer " can
// be a real token: at least one ASCII digit or uppercase letter. A run of
// only lowercase letters and . _ - is a placeholder.
func bearerValueLooksReal(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if ('0' <= c && c <= '9') || ('A' <= c && c <= 'Z') {
			return true
		}
	}
	return false
}

// Match returns only a stable pattern name; it never returns secret content.
func Match(value string) string {
	for _, p := range patterns {
		if p.confirm == nil {
			if p.re.MatchString(value) {
				return p.name
			}
			continue
		}
		for _, m := range p.re.FindAllStringSubmatch(value, -1) {
			v := m[0]
			if len(m) > 1 {
				v = m[len(m)-1]
			}
			if p.confirm(v) {
				return p.name
			}
		}
	}
	return ""
}

// SecretError is Reject's refusal. Its text stays
// "secret_like_content:<pattern>", the form the API and clients expect.
type SecretError struct{ Pattern string }

func (e *SecretError) Error() string { return "secret_like_content:" + e.Pattern }

// Reject returns a *SecretError naming the first matching pattern, or nil.
func Reject(value string) error {
	if p := Match(value); p != "" {
		return &SecretError{Pattern: p}
	}
	return nil
}

// SecretPattern reports the matched pattern when err (or an error it wraps)
// is a Reject refusal. Callers branch on it instead of on the error text.
func SecretPattern(err error) (string, bool) {
	var secret *SecretError
	if errors.As(err, &secret) {
		return secret.Pattern, true
	}
	return "", false
}
