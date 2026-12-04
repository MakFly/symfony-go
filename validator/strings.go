package validator

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// text extracts and normalizes the string validated by a string constraint.
// ok is false when there is nothing to validate: the value is null or empty,
// or it is not a string and the failure was reported on ctx.
func text(ctx *Context, constraint string, value any, normalizer func(string) string) (s string, ok bool) {
	s, ok = stringOf(ctx, constraint, value)
	if !ok || s == "" {
		return "", false
	}
	if normalizer != nil {
		s = normalizer(s)
	}
	return s, true
}

// stringOf extracts the string validated by a string constraint, the empty
// string included. ok is false when the value is null, or when it is not a
// string and the failure was reported on ctx.
func stringOf(ctx *Context, constraint string, value any) (s string, ok bool) {
	s, null, isString, err := stringValue(value)
	switch {
	case err != nil:
		ctx.Fail(fmt.Errorf("%s: %w", constraint, err))
		return "", false
	case null:
		return "", false
	case !isString:
		ctx.unexpected(constraint, "a string, a []byte or a fmt.Stringer", "string", value)
		return "", false
	}
	return s, true
}

// LengthUnit is the unit in which [Length] counts.
type LengthUnit int

const (
	// CountCodepoints counts Unicode code points, the runes of Go. It is the
	// default. Symfony: Length::COUNT_CODEPOINTS.
	CountCodepoints LengthUnit = iota
	// CountBytes counts bytes. Symfony: Length::COUNT_BYTES.
	CountBytes
)

// Length requires a string whose length is between Min and Max. Null is
// ignored, but, as in Symfony since 6.0, the empty string is measured like
// any other: Length{Min: 3} rejects it. In Go the empty string is also the
// zero value of a field absent from the input, so a field that is optional
// but must have a minimum length when given is declared as a *string, which
// stays nil when it is absent.
//
// A bound left at zero is not checked, and at least one of Min, Max and
// Exactly must be set.
//
// Symfony: Assert\Length.
type Length struct {
	// Min is the minimum length. Zero means no minimum.
	Min int
	// Max is the maximum length. Zero means no maximum.
	Max int
	// Exactly is a shortcut for Min and Max set to the same value.
	Exactly int
	// CountUnit selects what is counted: code points by default.
	CountUnit LengthUnit
	// Normalizer is applied to the string before it is measured, for example
	// strings.TrimSpace.
	Normalizer func(string) string
	// MinMessage overrides the message used when the string is too short.
	MinMessage string
	// MaxMessage overrides the message used when the string is too long.
	MaxMessage string
	// ExactMessage overrides the message used when Min equals Max.
	ExactMessage string
	// CharsetMessage overrides the message used when the string is not valid
	// UTF-8.
	CharsetMessage string
}

// bounds resolves the Exactly shortcut and checks a Min/Max/Exactly triple.
func bounds(lower, upper, exactly int) (lo, hi int, reason string) {
	if exactly != 0 {
		if lower != 0 && lower != exactly || upper != 0 && upper != exactly {
			return 0, 0, "Exactly cannot be combined with a different Min or Max"
		}
		lower, upper = exactly, exactly
	}
	switch {
	case lower < 0 || upper < 0:
		return 0, 0, "Min, Max and Exactly cannot be negative"
	case upper != 0 && upper < lower:
		return 0, 0, "Max cannot be lower than Min"
	}
	return lower, upper, ""
}

// Validate implements [Constraint].
func (c Length) Validate(value any, ctx *Context) {
	lower, upper, reason := bounds(c.Min, c.Max, c.Exactly)
	if reason == "" && lower == 0 && upper == 0 {
		reason = "either Min, Max or Exactly must be set"
	}
	if reason != "" {
		ctx.invalidDefinition("Length", reason)
		return
	}
	var length int
	switch c.CountUnit {
	case CountCodepoints, CountBytes:
	default:
		ctx.invalidDefinition("Length", fmt.Sprintf("unknown CountUnit %d", c.CountUnit))
		return
	}
	s, ok := stringOf(ctx, "Length", value)
	if !ok {
		return
	}
	if c.Normalizer != nil {
		s = c.Normalizer(s)
	}
	if c.CountUnit == CountBytes {
		length = len(s)
	} else {
		if !utf8.ValidString(s) {
			ctx.BuildViolation(messageOr(c.CharsetMessage, "This value does not match the expected {{ charset }} charset.")).
				SetParameter("{{ value }}", FormatValue(s)).
				SetParameter("{{ charset }}", "UTF-8").
				SetCode(CodeLengthInvalidCharacters).
				Add()
			return
		}
		length = utf8.RuneCountInString(s)
	}

	var message, code string
	var limit int
	switch {
	case upper != 0 && length > upper:
		limit, code = upper, CodeLengthTooLong
		message = messageOr(c.MaxMessage, "This value is too long. It should have {{ limit }} character or less.|This value is too long. It should have {{ limit }} characters or less.")
	case length < lower:
		limit, code = lower, CodeLengthTooShort
		message = messageOr(c.MinMessage, "This value is too short. It should have {{ limit }} character or more.|This value is too short. It should have {{ limit }} characters or more.")
	default:
		return
	}
	if lower == upper {
		code = CodeLengthNotEqual
		message = messageOr(c.ExactMessage, "This value should have exactly {{ limit }} character.|This value should have exactly {{ limit }} characters.")
	}
	b := ctx.BuildViolation(message).
		SetParameter("{{ value }}", FormatValue(s)).
		SetParameter("{{ limit }}", strconv.Itoa(limit)).
		SetParameter("{{ value_length }}", strconv.Itoa(length)).
		SetPlural(limit).
		SetCode(code)
	if lower != 0 {
		b.SetParameter("{{ min }}", strconv.Itoa(lower))
	}
	if upper != 0 {
		b.SetParameter("{{ max }}", strconv.Itoa(upper))
	}
	b.Add()
}

// EmailMode selects how strictly [Email] validates.
type EmailMode int

const (
	// EmailHTML5 applies the regular expression of the HTML5 email input and
	// requires a top-level domain. It is the default.
	// Symfony: Email::VALIDATION_MODE_HTML5.
	EmailHTML5 EmailMode = iota
	// EmailHTML5AllowNoTLD applies the same expression without requiring a
	// top-level domain, so that "user@localhost" is valid.
	// Symfony: Email::VALIDATION_MODE_HTML5_ALLOW_NO_TLD.
	EmailHTML5AllowNoTLD
)

const emailPattern = "^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)"

var (
	emailHTML5 = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(emailPattern + "+$") })
	emailNoTLD = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(emailPattern + "*$") })
)

// Email requires a valid email address. Null and empty strings are ignored.
//
// Symfony: Assert\Email, in its default "html5" mode.
type Email struct {
	// Message overrides "This value is not a valid email address.".
	Message string
	// Mode selects the validation mode, [EmailHTML5] by default.
	Mode EmailMode
	// Normalizer is applied to the string before validation.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c Email) Validate(value any, ctx *Context) {
	var pattern *regexp.Regexp
	switch c.Mode {
	case EmailHTML5:
		pattern = emailHTML5()
	case EmailHTML5AllowNoTLD:
		pattern = emailNoTLD()
	default:
		ctx.invalidDefinition("Email", fmt.Sprintf("unknown Mode %d", c.Mode))
		return
	}
	s, ok := text(ctx, "Email", value, c.Normalizer)
	if !ok || pattern.MatchString(s) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value is not a valid email address.")).
		SetParameter("{{ value }}", FormatValue(s)).
		SetCode(CodeEmailInvalidFormat).
		Add()
}

// urlRemainder matches what follows "scheme://" in a URL: optional basic
// auth, host, optional port, path, query and fragment. It is Symfony's
// UrlValidator::PATTERN, except for IPv6 literals, which are captured here and
// parsed with net/netip.
var urlRemainder = sync.OnceValue(func() *regexp.Regexp {
	const (
		escape   = `%[0-9A-Fa-f]{2}`
		userinfo = `(?:(?:[\pL\pN\-._~!$&'()*+,;=]|` + escape + `)+(?::(?:[:\pL\pN\-._~!$&'()*+,;=]|` + escape + `)*)?@)?`
		domain   = `(?:(?:[\pL\pN\pS\pM\-_]+\.)+(?:xn--[a-z0-9-]+|[\pL\pN\pM]+)|[a-z0-9\-_]+)\.?`
		ipv4     = `\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}`
		ipv6     = `\[[0-9a-f:.]+\]`
		port     = `(?::[0-9]+)?`
		path     = `(?:/(?:[\pL\pN\pS\pM\-._~!$&'()*+,;=:@]|` + escape + `)*)*`
		query    = `(?:\?(?:[\pL\pN\-._~!$&'()*+,;=:@/?\[\]]|` + escape + `)*)?`
		fragment = `(?:#(?:[\pL\pN\-._~!$&'()*+,;=:@/?#]|` + escape + `)*)?`
	)
	return regexp.MustCompile(`(?i)^` + userinfo + `(` + domain + `|` + ipv4 + `|` + ipv6 + `)` + port + path + query + fragment + `$`)
})

// URL requires an absolute URL. Null and empty strings are ignored.
//
// Symfony: Assert\Url.
type URL struct {
	// Message overrides "This value is not a valid URL.".
	Message string
	// TLDMessage overrides "This URL is missing a top-level domain.".
	TLDMessage string
	// Protocols lists the accepted schemes, "http" and "https" by default.
	// The single entry "*" accepts any scheme.
	Protocols []string
	// RelativeProtocol also accepts protocol-relative URLs such as
	// "//example.com".
	RelativeProtocol bool
	// RequireTLD requires the host to have a top-level domain, which rejects
	// "http://localhost" and IP addresses.
	RequireTLD bool
	// Normalizer is applied to the string before validation.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c URL) Validate(value any, ctx *Context) {
	s, ok := text(ctx, "URL", value, c.Normalizer)
	if !ok {
		return
	}
	host, valid := c.host(s)
	if !valid {
		ctx.BuildViolation(messageOr(c.Message, "This value is not a valid URL.")).
			SetParameter("{{ value }}", FormatValue(s)).
			SetCode(CodeURLInvalid).
			Add()
		return
	}
	if !c.RequireTLD {
		return
	}
	_, ipErr := netip.ParseAddr(strings.Trim(host, "[]"))
	if ipErr == nil || !strings.Contains(strings.TrimSuffix(host, "."), ".") {
		ctx.BuildViolation(messageOr(c.TLDMessage, "This URL is missing a top-level domain.")).
			SetParameter("{{ value }}", FormatValue(s)).
			SetCode(CodeURLMissingTLD).
			Add()
	}
}

// host returns the host of the URL s, and whether s is a valid URL.
func (c URL) host(s string) (string, bool) {
	// regexp reads an invalid byte as U+FFFD, a symbol that \pS accepts; PCRE
	// in UTF-8 mode fails on it.
	if !utf8.ValidString(s) {
		return "", false
	}
	rest, relative := strings.CutPrefix(s, "//")
	if !relative || !c.RelativeProtocol {
		scheme, after, found := strings.Cut(s, "://")
		if !found || !c.allows(scheme) {
			return "", false
		}
		rest = after
	}
	match := urlRemainder().FindStringSubmatch(rest)
	if match == nil {
		return "", false
	}
	host := match[1]
	if strings.HasPrefix(host, "[") {
		addr, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", false
		}
	}
	return host, true
}

func (c URL) allows(scheme string) bool {
	if len(c.Protocols) == 0 {
		return strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")
	}
	if len(c.Protocols) == 1 && c.Protocols[0] == "*" {
		// RFC 3986: scheme = ALPHA *( ALPHA / DIGIT / "+" / "-" / "." )
		for i, r := range scheme {
			letter := isLower(r) || isUpper(r)
			if !letter && (i == 0 || !isDigit(r) && r != '+' && r != '-' && r != '.') {
				return false
			}
		}
		return scheme != ""
	}
	return slices.ContainsFunc(c.Protocols, func(p string) bool { return strings.EqualFold(p, scheme) })
}

// Regex requires a string that matches a regular expression, anywhere in the
// string unless the pattern is anchored. Null and empty strings are ignored.
//
// Symfony: Assert\Regex.
type Regex struct {
	// Pattern is a *regexp.Regexp, or a string in RE2 syntax that is compiled
	// on every validation. Prefer a *regexp.Regexp compiled once.
	Pattern any
	// Message overrides "This value is not valid.".
	Message string
	// NotMatch inverts the constraint: the string must not match the pattern.
	// Symfony: match: false.
	NotMatch bool
	// Normalizer is applied to the string before validation.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c Regex) Validate(value any, ctx *Context) {
	var pattern *regexp.Regexp
	switch p := c.Pattern.(type) {
	case *regexp.Regexp:
		pattern = p
	case string:
		compiled, err := regexp.Compile(p)
		if err != nil {
			ctx.invalidDefinition("Regex", "invalid Pattern: "+err.Error())
			return
		}
		pattern = compiled
	default:
		ctx.invalidDefinition("Regex", fmt.Sprintf("Pattern must be a *regexp.Regexp or a string, got %T", c.Pattern))
		return
	}
	if pattern == nil {
		ctx.invalidDefinition("Regex", "Pattern must be set")
		return
	}
	s, ok := text(ctx, "Regex", value, c.Normalizer)
	if !ok || pattern.MatchString(s) != c.NotMatch {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value is not valid.")).
		SetParameter("{{ value }}", FormatValue(s)).
		SetParameter("{{ pattern }}", pattern.String()).
		SetCode(CodeRegexFailed).
		Add()
}

// UUID requires a canonical RFC 4122 or RFC 9562 UUID:
// "xxxxxxxx-xxxx-Vxxx-Nxxx-xxxxxxxxxxxx" with V an accepted version and N the
// RFC variant. Null and empty strings are ignored.
//
// Symfony: Assert\Uuid, in its default strict mode.
type UUID struct {
	// Message overrides "This is not a valid UUID.".
	Message string
	// Versions lists the accepted versions, 1 to 8 by default.
	Versions []int
	// Normalizer is applied to the string before validation.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c UUID) Validate(value any, ctx *Context) {
	s, ok := text(ctx, "UUID", value, c.Normalizer)
	if !ok {
		return
	}
	for _, code := range c.check(s) {
		ctx.BuildViolation(messageOr(c.Message, "This is not a valid UUID.")).
			SetParameter("{{ value }}", FormatValue(s)).
			SetCode(code).
			Add()
	}
}

// check returns the error codes of s, following Symfony's
// UuidValidator::validateStrict().
func (c UUID) check(s string) []string {
	const (
		length          = 36
		lastHyphen      = 23
		versionPosition = 14
		variantPosition = 19
	)
	hyphen := 8
	for i := range length {
		if i >= len(s) {
			return []string{CodeUUIDTooShort}
		}
		if s[i] == '-' {
			if i != hyphen {
				return []string{CodeUUIDInvalidHyphenPlacement}
			}
			if hyphen < lastHyphen {
				hyphen += 5
			}
			continue
		}
		if !isHexDigit(rune(s[i])) {
			return []string{CodeUUIDInvalidCharacters}
		}
		if i == hyphen {
			return []string{CodeUUIDInvalidHyphenPlacement}
		}
	}
	var codes []string
	if len(s) > length {
		codes = append(codes, CodeUUIDTooLong)
	}
	version := int(s[versionPosition] - '0')
	if len(c.Versions) == 0 && (version < 1 || version > 8) || len(c.Versions) > 0 && !slices.Contains(c.Versions, version) {
		codes = append(codes, CodeUUIDInvalidVersion)
	}
	// The two most significant bits of the variant must be "10".
	if variant, _ := strconv.ParseUint(s[variantPosition:variantPosition+1], 16, 8); variant&0b1100 != 0b1000 {
		codes = append(codes, CodeUUIDInvalidVariant)
	}
	return codes
}

// IPVersion selects the IP versions accepted by [IP].
type IPVersion int

const (
	// IPv4 accepts IPv4 addresses only. Symfony: Ip::V4.
	IPv4 IPVersion = 4
	// IPv6 accepts IPv6 addresses only. Symfony: Ip::V6.
	IPv6 IPVersion = 6
	// IPAll accepts IPv4 and IPv6 addresses. Symfony: Ip::ALL.
	IPAll IPVersion = 46
)

// IP requires an IP address, IPv4 by default as in Symfony. Null and empty
// strings are ignored.
//
// Symfony: Assert\Ip.
type IP struct {
	// Message overrides "This is not a valid IP address.".
	Message string
	// Version selects the accepted versions: [IPv4] (the default, also for
	// the zero value), [IPv6] or [IPAll]. The literals 4 and 6 work as well.
	Version IPVersion
	// Normalizer is applied to the string before validation.
	Normalizer func(string) string
}

// Validate implements [Constraint].
func (c IP) Validate(value any, ctx *Context) {
	version := c.Version
	switch version {
	case 0:
		version = IPv4
	case IPv4, IPv6, IPAll:
	default:
		ctx.invalidDefinition("IP", fmt.Sprintf("unknown Version %d, use IPv4, IPv6 or IPAll", c.Version))
		return
	}
	s, ok := text(ctx, "IP", value, c.Normalizer)
	if !ok {
		return
	}
	addr, err := netip.ParseAddr(s)
	valid := err == nil && addr.Zone() == ""
	switch version {
	case IPv4:
		valid = valid && addr.Is4()
	case IPv6:
		valid = valid && addr.Is6()
	}
	if valid {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This is not a valid IP address.")).
		SetParameter("{{ value }}", FormatValue(s)).
		SetCode(CodeIPInvalid).
		Add()
}

// Hostname requires a valid host name with a top-level domain that is not one
// of the reserved "example", "invalid", "localhost" and "test". Null and
// empty strings are ignored.
//
// Symfony: Assert\Hostname.
type Hostname struct {
	// Message overrides "This value is not a valid hostname.".
	Message string
	// AllowNoTLD also accepts single-label names such as "localhost" and
	// reserved top-level domains. Symfony: requireTld: false.
	AllowNoTLD bool
}

// Validate implements [Constraint].
func (c Hostname) Validate(value any, ctx *Context) {
	s, ok := text(ctx, "Hostname", value, nil)
	if !ok {
		return
	}
	if isHostname(s) && (c.AllowNoTLD || hasPublicTLD(s)) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value is not a valid hostname.")).
		SetParameter("{{ value }}", FormatValue(s)).
		SetCode(CodeHostnameInvalid).
		Add()
}

// isHostname applies the rules of RFC 1123: labels of 1 to 63 letters, digits
// and hyphens that neither start nor end with a hyphen, 253 bytes in total.
func isHostname(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !isDigit(r) && !isLower(r) && !isUpper(r) && r != '-' {
				return false
			}
		}
	}
	return true
}

// hasPublicTLD reports whether s has a top-level domain that RFC 2606 does
// not reserve.
func hasPublicTLD(s string) bool {
	dot := strings.LastIndexByte(s, '.')
	if dot < 0 {
		return false
	}
	switch s[dot+1:] {
	case "example", "invalid", "localhost", "test":
		return false
	}
	return true
}

// JSON requires a string, or a []byte, holding valid JSON. Null and empty
// strings are ignored.
//
// Symfony: Assert\Json.
type JSON struct {
	// Message overrides "This value should be valid JSON.".
	Message string
}

// Validate implements [Constraint].
func (c JSON) Validate(value any, ctx *Context) {
	s, ok := text(ctx, "JSON", value, nil)
	// encoding/json accepts invalid UTF-8 in strings; JSON text is UTF-8 and
	// PHP's parser rejects it.
	if !ok || json.Valid([]byte(s)) && utf8.ValidString(s) {
		return
	}
	ctx.BuildViolation(messageOr(c.Message, "This value should be valid JSON.")).
		SetParameter("{{ value }}", FormatValue(s)).
		SetCode(CodeJSONInvalid).
		Add()
}
