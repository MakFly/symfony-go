package validator_test

import (
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

type status string

type label struct{ text string }

func (l label) String() string { return l.text }

type pointerLabel struct{ text string }

func (l *pointerLabel) String() string { return l.text }

func TestLength(t *testing.T) {
	tooShort := []string{validator.CodeLengthTooShort}
	tooLong := []string{validator.CodeLengthTooLong}
	notEqual := []string{validator.CodeLengthNotEqual}
	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.Length{Min: 3}},
		{name: "nil pointer is ignored", value: (*string)(nil), constraint: validator.Length{Min: 3}},
		{name: "empty string is measured", value: "", constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "pointer to empty string is measured", value: ptr(""), constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "min boundary", value: "abc", constraint: validator.Length{Min: 3}},
		{
			name: "below min", value: "ab", constraint: validator.Length{Min: 3},
			want: tooShort, message: "This value is too short. It should have 3 characters or more.",
		},
		{name: "max boundary", value: "abc", constraint: validator.Length{Max: 3}},
		{
			name: "above max", value: "abcd", constraint: validator.Length{Max: 3},
			want: tooLong, message: "This value is too long. It should have 3 characters or less.",
		},
		{
			name: "singular form", value: "ab", constraint: validator.Length{Max: 1},
			want: tooLong, message: "This value is too long. It should have 1 character or less.",
		},
		{name: "accents count as one", value: "héllo", constraint: validator.Length{Min: 5, Max: 5}},
		{name: "emoji count as one", value: "👍👍", constraint: validator.Length{Max: 2}},
		{name: "cjk", value: "日本語", constraint: validator.Length{Exactly: 3}},
		{name: "emoji in bytes", value: "👍👍", constraint: validator.Length{Max: 2, CountUnit: validator.CountBytes}, want: tooLong},
		{name: "bytes boundary", value: "é", constraint: validator.Length{Exactly: 2, CountUnit: validator.CountBytes}},
		{
			name: "exactly, too short", value: "ab", constraint: validator.Length{Exactly: 3},
			want: notEqual, message: "This value should have exactly 3 characters.",
		},
		{name: "exactly, too long", value: "abcd", constraint: validator.Length{Exactly: 3}, want: notEqual},
		{name: "exactly", value: "abc", constraint: validator.Length{Exactly: 3}},
		{
			name: "min equal to max is exact", value: "ab", constraint: validator.Length{Min: 1, Max: 1},
			want: notEqual, message: "This value should have exactly 1 character.",
		},
		{name: "exactly with the same min", value: "abc", constraint: validator.Length{Exactly: 3, Min: 3}},
		{name: "invalid utf-8", value: "a\xff", constraint: validator.Length{Min: 1}, want: []string{validator.CodeLengthInvalidCharacters}, message: "This value does not match the expected UTF-8 charset."},
		{name: "invalid utf-8 in bytes", value: "a\xff", constraint: validator.Length{Exactly: 2, CountUnit: validator.CountBytes}},
		{name: "pointer", value: ptr("ab"), constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "named string type", value: status("ab"), constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "bytes", value: []byte("ab"), constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "stringer", value: label{"ab"}, constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "stringer on pointer receiver", value: &pointerLabel{"ab"}, constraint: validator.Length{Min: 3}, want: tooShort},
		{name: "normalizer", value: "  ab  ", constraint: validator.Length{Max: 2, Normalizer: strings.TrimSpace}},
		{name: "normalizer to empty", value: "   ", constraint: validator.Length{Min: 1, Normalizer: strings.TrimSpace}, want: tooShort},
		{
			name: "custom message", value: "ab", constraint: validator.Length{Min: 3, MinMessage: "{{ value }} has {{ value_length }} of {{ limit }}."},
			want: tooShort, message: `"ab" has 2 of 3.`,
		},
		{
			name: "custom plural message", value: "abc", constraint: validator.Length{Max: 1, MaxMessage: "One char.|{{ limit }} chars."},
			want: tooLong, message: "One char.",
		},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "int", value: 123, constraint: validator.Length{Min: 1}},
		{name: "pointer to int", value: ptr(123), constraint: validator.Length{Min: 1}},
		{name: "slice", value: []string{"a"}, constraint: validator.Length{Min: 1}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no bound", value: "a", constraint: validator.Length{}},
		{name: "no bound, even for nil", value: nil, constraint: validator.Length{}},
		{name: "negative", value: "a", constraint: validator.Length{Min: -1}},
		{name: "max below min", value: "a", constraint: validator.Length{Min: 5, Max: 2}},
		{name: "exactly with another min", value: "a", constraint: validator.Length{Exactly: 3, Min: 2}},
		{name: "unknown unit", value: "a", constraint: validator.Length{Min: 1, CountUnit: 9}},
	})
}

func TestLengthViolationDetails(t *testing.T) {
	constraint := validator.Length{Min: 6, Max: 10}
	violations := validate(t, ptr("héllo"), constraint)
	if len(violations) != 1 {
		t.Fatalf("got %d violations, want 1", len(violations))
	}
	v := violations[0]
	wantParams := map[string]string{
		"{{ value }}":        `"héllo"`,
		"{{ limit }}":        "6",
		"{{ value_length }}": "5",
		"{{ min }}":          "6",
		"{{ max }}":          "10",
	}
	if !maps.Equal(v.Parameters, wantParams) {
		t.Errorf("Parameters = %v, want %v", v.Parameters, wantParams)
	}
	wantTemplate := "This value is too short. It should have {{ limit }} character or more.|This value is too short. It should have {{ limit }} characters or more."
	if v.MessageTemplate != wantTemplate {
		t.Errorf("MessageTemplate = %q", v.MessageTemplate)
	}
	if v.PropertyPath != "" {
		t.Errorf("PropertyPath = %q, want the root", v.PropertyPath)
	}
	if s, ok := v.InvalidValue.(*string); !ok || *s != "héllo" {
		t.Errorf("InvalidValue = %#v, want the validated pointer", v.InvalidValue)
	}
	if got, ok := v.Constraint.(validator.Length); !ok || got.Min != 6 {
		t.Errorf("Constraint = %#v, want %#v", v.Constraint, constraint)
	}
}

func TestEmail(t *testing.T) {
	invalid := []string{validator.CodeEmailInvalidFormat}
	noTLD := validator.Email{Mode: validator.EmailHTML5AllowNoTLD}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Email{}},
		{name: "empty", value: "", constraint: validator.Email{}},
		{name: "simple", value: "user@example.com", constraint: validator.Email{}},
		{name: "plus and subdomain", value: "first.last+tag@sub.example.co.uk", constraint: validator.Email{}},
		{name: "symbols in local part", value: "o'brien!#$%&*/=?^_`{|}~-@example.com", constraint: validator.Email{}},
		{name: "pointer", value: ptr("user@example.com"), constraint: validator.Email{}},
		{name: "no at", value: "user.example.com", constraint: validator.Email{}, want: invalid, message: "This value is not a valid email address."},
		{name: "no domain", value: "user@", constraint: validator.Email{}, want: invalid},
		{name: "no local part", value: "@example.com", constraint: validator.Email{}, want: invalid},
		{name: "two at", value: "user@@example.com", constraint: validator.Email{}, want: invalid},
		{name: "double dot in domain", value: "user@example..com", constraint: validator.Email{}, want: invalid},
		{name: "leading hyphen in domain", value: "user@-example.com", constraint: validator.Email{}, want: invalid},
		{name: "space", value: "us er@example.com", constraint: validator.Email{}, want: invalid},
		{name: "trailing newline", value: "user@example.com\n", constraint: validator.Email{}, want: invalid},
		{name: "unicode local part", value: "üser@example.com", constraint: validator.Email{}, want: invalid},
		{name: "no tld", value: "user@localhost", constraint: validator.Email{}, want: invalid},
		{name: "no tld allowed", value: "user@localhost", constraint: noTLD},
		{name: "no tld allowed still needs a domain", value: "user@", constraint: noTLD, want: invalid},
		{name: "normalizer", value: " user@example.com ", constraint: validator.Email{Normalizer: strings.TrimSpace}},
		{name: "label of 63", value: "user@" + strings.Repeat("a", 63) + ".com", constraint: validator.Email{}},
		{name: "label of 64", value: "user@" + strings.Repeat("a", 64) + ".com", constraint: validator.Email{}, want: invalid},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "int", value: 1, constraint: validator.Email{}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "unknown mode", value: "user@example.com", constraint: validator.Email{Mode: 7}},
	})
}

func TestURL(t *testing.T) {
	invalid := []string{validator.CodeURLInvalid}
	missingTLD := []string{validator.CodeURLMissingTLD}
	requireTLD := validator.URL{RequireTLD: true}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.URL{}},
		{name: "empty", value: "", constraint: validator.URL{}},
		{name: "http", value: "http://example.com", constraint: validator.URL{}},
		{name: "https with path, query and fragment", value: "https://example.com/a/b%20c?x=1&y[]=2#top", constraint: validator.URL{}},
		{name: "upper case", value: "HTTP://EXAMPLE.COM", constraint: validator.URL{}},
		{name: "localhost", value: "http://localhost", constraint: validator.URL{}},
		{name: "port", value: "http://localhost:8080/", constraint: validator.URL{}},
		{name: "ipv4", value: "http://127.0.0.1:8080/", constraint: validator.URL{}},
		{name: "ipv6", value: "http://[::1]:8080/", constraint: validator.URL{}},
		{name: "ipv6 full", value: "http://[2001:db8::ff00:42:8329]/", constraint: validator.URL{}},
		{name: "basic auth", value: "http://user:pa%24s@example.com", constraint: validator.URL{}},
		{name: "idn", value: "http://münchen.de/straße", constraint: validator.URL{}},
		{name: "punycode", value: "http://xn--mnchen-3ya.de", constraint: validator.URL{}},
		{name: "trailing dot", value: "http://example.com.", constraint: validator.URL{}},
		{name: "no scheme", value: "example.com", constraint: validator.URL{}, want: invalid, message: "This value is not a valid URL."},
		{name: "other scheme", value: "ftp://example.com", constraint: validator.URL{}, want: invalid},
		{name: "javascript", value: "javascript:alert(1)", constraint: validator.URL{}, want: invalid},
		{name: "no host", value: "http://", constraint: validator.URL{}, want: invalid},
		{name: "only a path", value: "http:///path", constraint: validator.URL{}, want: invalid},
		{name: "space in host", value: "http://exa mple.com", constraint: validator.URL{}, want: invalid},
		{name: "space in path", value: "http://example.com/a b", constraint: validator.URL{}, want: invalid},
		{name: "bad escape", value: "http://example.com/%zz", constraint: validator.URL{}, want: invalid},
		{name: "bad ipv6", value: "http://[::fffff]/", constraint: validator.URL{}, want: invalid},
		{name: "ipv4 in brackets", value: "http://[127.0.0.1]/", constraint: validator.URL{}, want: invalid},
		{name: "two ports", value: "http://example.com:80:80", constraint: validator.URL{}, want: invalid},
		{name: "trailing newline", value: "http://example.com\n", constraint: validator.URL{}, want: invalid},
		{name: "relative protocol rejected", value: "//example.com", constraint: validator.URL{}, want: invalid},
		{name: "relative protocol", value: "//example.com", constraint: validator.URL{RelativeProtocol: true}},
		{name: "relative protocol still accepts a scheme", value: "https://example.com", constraint: validator.URL{RelativeProtocol: true}},
		{name: "custom protocol", value: "ftp://example.com", constraint: validator.URL{Protocols: []string{"ftp", "sftp"}}},
		{name: "custom protocol excludes http", value: "http://example.com", constraint: validator.URL{Protocols: []string{"ftp"}}, want: invalid},
		{name: "any protocol", value: "git+ssh://example.com/repo.git", constraint: validator.URL{Protocols: []string{"*"}}},
		{name: "any protocol needs a letter first", value: "1http://example.com", constraint: validator.URL{Protocols: []string{"*"}}, want: invalid},
		{name: "any protocol needs a scheme", value: "://example.com", constraint: validator.URL{Protocols: []string{"*"}}, want: invalid},
		{name: "tld", value: "http://example.com", constraint: requireTLD},
		{name: "tld missing", value: "http://localhost", constraint: requireTLD, want: missingTLD, message: "This URL is missing a top-level domain."},
		{name: "tld missing with trailing dot", value: "http://localhost.", constraint: requireTLD, want: missingTLD},
		{name: "tld missing on ipv4", value: "http://127.0.0.1", constraint: requireTLD, want: missingTLD},
		{name: "tld missing on ipv6", value: "http://[::1]", constraint: requireTLD, want: missingTLD},
		{name: "invalid wins over tld", value: "localhost", constraint: requireTLD, want: invalid},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "bool", value: true, constraint: validator.URL{}},
	})
}

func TestRegex(t *testing.T) {
	failed := []string{validator.CodeRegexFailed}
	lower := regexp.MustCompile(`^[a-z]+$`)
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Regex{Pattern: lower}},
		{name: "empty", value: "", constraint: validator.Regex{Pattern: lower}},
		{name: "match", value: "abc", constraint: validator.Regex{Pattern: lower}},
		{name: "no match", value: "abc1", constraint: validator.Regex{Pattern: lower}, want: failed, message: "This value is not valid."},
		{name: "string pattern", value: "abc1", constraint: validator.Regex{Pattern: `^[a-z]+$`}, want: failed},
		{name: "unanchored pattern matches anywhere", value: "abc1", constraint: validator.Regex{Pattern: `\d`}},
		{name: "not match, matching", value: "abc1", constraint: validator.Regex{Pattern: `\d`, NotMatch: true}, want: failed},
		{name: "not match, clean", value: "abc", constraint: validator.Regex{Pattern: `\d`, NotMatch: true}},
		{name: "pointer", value: ptr("ABC"), constraint: validator.Regex{Pattern: lower}, want: failed},
		{name: "normalizer", value: "ABC", constraint: validator.Regex{Pattern: lower, Normalizer: strings.ToLower}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no pattern", value: "a", constraint: validator.Regex{}},
		{name: "nil regexp", value: "a", constraint: validator.Regex{Pattern: (*regexp.Regexp)(nil)}},
		{name: "invalid pattern", value: "a", constraint: validator.Regex{Pattern: `(`}},
		{name: "unsupported pattern type", value: "a", constraint: validator.Regex{Pattern: 42}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "int", value: 1, constraint: validator.Regex{Pattern: lower}},
	})
}

func TestUUID(t *testing.T) {
	const v4 = "f47ac10b-58cc-4372-a567-0e02b2c3d479"
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.UUID{}},
		{name: "empty", value: "", constraint: validator.UUID{}},
		{name: "v4", value: v4, constraint: validator.UUID{}},
		{name: "v1", value: "6ba7b810-9dad-11d1-80b4-00c04fd430c8", constraint: validator.UUID{}},
		{name: "v7", value: "018f4e6a-7b1c-7def-8abc-0123456789ab", constraint: validator.UUID{}},
		{name: "upper case", value: strings.ToUpper(v4), constraint: validator.UUID{}},
		{name: "accepted version", value: v4, constraint: validator.UUID{Versions: []int{4, 7}}},
		{name: "rejected version", value: v4, constraint: validator.UUID{Versions: []int{1}}, want: []string{validator.CodeUUIDInvalidVersion}, message: "This is not a valid UUID."},
		{name: "too short", value: v4[:35], constraint: validator.UUID{}, want: []string{validator.CodeUUIDTooShort}},
		{name: "too long", value: v4 + "0", constraint: validator.UUID{}, want: []string{validator.CodeUUIDTooLong}},
		{name: "invalid character", value: "g47ac10b-58cc-4372-a567-0e02b2c3d479", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidCharacters}},
		{name: "no hyphens", value: "f47ac10b58cc4372a5670e02b2c3d479", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidHyphenPlacement}},
		{name: "misplaced hyphen", value: "f47ac10-b58cc-4372-a567-0e02b2c3d479", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidHyphenPlacement}},
		{name: "braces", value: "{" + v4 + "}", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidCharacters}},
		{name: "invalid variant", value: "f47ac10b-58cc-4372-c567-0e02b2c3d479", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidVariant}},
		{
			name: "nil uuid", value: "00000000-0000-0000-0000-000000000000", constraint: validator.UUID{},
			want: []string{validator.CodeUUIDInvalidVersion, validator.CodeUUIDInvalidVariant},
		},
		{name: "version 9", value: "f47ac10b-58cc-9372-a567-0e02b2c3d479", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidVersion}},
		{name: "unicode", value: "f47ac10b-58cc-4372-a567-0e02b2c3d47é", constraint: validator.UUID{}, want: []string{validator.CodeUUIDInvalidCharacters}},
		{name: "normalizer", value: " " + v4 + " ", constraint: validator.UUID{Normalizer: strings.TrimSpace}},
	})
}

func TestIP(t *testing.T) {
	invalid := []string{validator.CodeIPInvalid}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.IP{}},
		{name: "empty", value: "", constraint: validator.IP{}},
		{name: "v4 by default", value: "192.168.1.1", constraint: validator.IP{}},
		{name: "v6 rejected by default", value: "::1", constraint: validator.IP{}, want: invalid, message: "This is not a valid IP address."},
		{name: "v4 explicit", value: "0.0.0.0", constraint: validator.IP{Version: validator.IPv4}},
		{name: "v4 literal", value: "255.255.255.255", constraint: validator.IP{Version: 4}},
		{name: "v6", value: "2001:db8::ff00:42:8329", constraint: validator.IP{Version: validator.IPv6}},
		{name: "v6 literal", value: "::1", constraint: validator.IP{Version: 6}},
		{name: "v6 rejects v4", value: "192.168.1.1", constraint: validator.IP{Version: validator.IPv6}, want: invalid},
		{name: "v6 accepts v4-mapped", value: "::ffff:192.168.1.1", constraint: validator.IP{Version: validator.IPv6}},
		{name: "v4 rejects v4-mapped", value: "::ffff:192.168.1.1", constraint: validator.IP{Version: validator.IPv4}, want: invalid},
		{name: "all accepts v4", value: "192.168.1.1", constraint: validator.IP{Version: validator.IPAll}},
		{name: "all accepts v6", value: "::1", constraint: validator.IP{Version: validator.IPAll}},
		{name: "octet out of range", value: "256.1.1.1", constraint: validator.IP{}, want: invalid},
		{name: "three octets", value: "1.2.3", constraint: validator.IP{}, want: invalid},
		{name: "leading zero", value: "01.2.3.4", constraint: validator.IP{}, want: invalid},
		{name: "zone", value: "fe80::1%eth0", constraint: validator.IP{Version: validator.IPAll}, want: invalid},
		{name: "cidr", value: "10.0.0.0/8", constraint: validator.IP{}, want: invalid},
		{name: "hostname", value: "example.com", constraint: validator.IP{Version: validator.IPAll}, want: invalid},
		{name: "normalizer", value: " 10.0.0.1 ", constraint: validator.IP{Normalizer: strings.TrimSpace}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "unknown version", value: "10.0.0.1", constraint: validator.IP{Version: 5}},
	})
}

func TestHostname(t *testing.T) {
	invalid := []string{validator.CodeHostnameInvalid}
	noTLD := validator.Hostname{AllowNoTLD: true}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Hostname{}},
		{name: "empty", value: "", constraint: validator.Hostname{}},
		{name: "domain", value: "example.com", constraint: validator.Hostname{}},
		{name: "subdomain", value: "a-b.sub.example.co.uk", constraint: validator.Hostname{}},
		{name: "trailing dot", value: "example.com.", constraint: validator.Hostname{}},
		{name: "single label", value: "localhost", constraint: validator.Hostname{}, want: invalid, message: "This value is not a valid hostname."},
		{name: "single label allowed", value: "localhost", constraint: noTLD},
		{name: "reserved tld", value: "app.test", constraint: validator.Hostname{}, want: invalid},
		{name: "reserved tld allowed", value: "app.test", constraint: noTLD},
		{name: "leading hyphen", value: "-bad.com", constraint: noTLD, want: invalid},
		{name: "trailing hyphen", value: "bad-.com", constraint: noTLD, want: invalid},
		{name: "underscore", value: "exa_mple.com", constraint: noTLD, want: invalid},
		{name: "empty label", value: "a..b.com", constraint: noTLD, want: invalid},
		{name: "only a dot", value: ".", constraint: noTLD, want: invalid},
		{name: "unicode", value: "münchen.de", constraint: noTLD, want: invalid},
		{name: "space", value: "exa mple.com", constraint: noTLD, want: invalid},
		{name: "label of 63", value: strings.Repeat("a", 63) + ".com", constraint: validator.Hostname{}},
		{name: "label of 64", value: strings.Repeat("a", 64) + ".com", constraint: validator.Hostname{}, want: invalid},
		{name: "253 bytes", value: strings.Repeat("a.", 125) + "com", constraint: validator.Hostname{}},
		{name: "254 bytes", value: strings.Repeat("a.", 125) + "comm", constraint: validator.Hostname{}, want: invalid},
	})
}

func TestJSON(t *testing.T) {
	invalid := []string{validator.CodeJSONInvalid}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.JSON{}},
		{name: "empty", value: "", constraint: validator.JSON{}},
		{name: "object", value: `{"a": [1, 2, {"b": null}]}`, constraint: validator.JSON{}},
		{name: "scalar", value: `null`, constraint: validator.JSON{}},
		{name: "bytes", value: []byte(`[1]`), constraint: validator.JSON{}},
		{name: "raw message", value: json.RawMessage(`{"a":1}`), constraint: validator.JSON{}},
		{name: "truncated", value: `[1, 2`, constraint: validator.JSON{}, want: invalid, message: "This value should be valid JSON."},
		{name: "single quotes", value: `{'a': 1}`, constraint: validator.JSON{}, want: invalid},
		{name: "trailing comma", value: `[1,]`, constraint: validator.JSON{}, want: invalid},
		{name: "invalid bytes", value: []byte(`{`), constraint: validator.JSON{}, want: invalid},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "map", value: map[string]int{"a": 1}, constraint: validator.JSON{}},
	})
}
