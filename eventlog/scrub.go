package eventlog

import (
	"net/netip"
	"regexp"
	"strings"
)

// Every host name AWS hands out ends in one of these, sometimes with a port.
var hostName = regexp.MustCompile(`(?i)\b[a-z0-9_.-]+\.(amazonaws\.com(\.cn)?|on\.aws|api\.aws)\b(:\d+)?`)

var (
	// Inside AWS a server is also known by its address with dashes in it.
	ec2Name = regexp.MustCompile(`(?i)\bip-\d+-\d+-\d+-\d+\b(\.[a-z0-9.-]*internal)?`)
	// Takes the whole run of numbers and dots, to see that there are just four.
	dotted = regexp.MustCompile(`\d+(\.\d+){3,}(:\d+)?`)
	// Anything with two colons in it, which may or may not be an IPv6 address.
	colons = regexp.MustCompile(`\[?[0-9a-fA-F.]*:[0-9a-fA-F.]*:[0-9a-fA-F:.]*(\](:\d+)?)?`)
	// The words that come before an engine's version number.
	versionWord = regexp.MustCompile(`(?i)(version|postgresql|mysql|redis|valkey|mongodb|docdb|aurora)[ :=]*v?$`)

	// An ARN runs to the next space or quote, less any punctuation after it.
	arn     = regexp.MustCompile(`\barn:aws[a-z-]*:[^\s"']*[^\s"'.,:;()\[\]]`)
	account = regexp.MustCompile(`\d+`)
	// Organizations are o- and their policies p-, then at least 8 characters.
	organization = regexp.MustCompile(`\b(o-[a-z0-9]{10,32}|p-[a-zA-Z0-9_]{8,128})\b`)
	// Access keys, and the IDs of users and roles that look like them.
	accessKey = regexp.MustCompile(`\b(AKIA|ASIA|AIDA|AROA)[A-Z0-9]{16}\b`)
)

// Scrub takes database addresses and account numbers out of a piece of text.
func Scrub(s string) string {
	return scrubIDs(scrubAddresses(s))
}

// scrubAddresses takes out ARNs, host names and IP addresses.
func scrubAddresses(s string) string {
	s = arn.ReplaceAllString(s, "<arn>") // first, because it's full of colons
	s = hostName.ReplaceAllString(s, "<address>")
	s = ec2Name.ReplaceAllString(s, "<address>")
	s = scrubIPv6(s) // first, because some IPv6 addresses end in an IPv4 one
	return scrubIPv4(s)
}

// scrubIDs takes out account numbers and the other IDs that AWS gives out.
func scrubIDs(s string) string {
	s = organization.ReplaceAllString(s, "<organization>")
	s = accessKey.ReplaceAllString(s, "<key>")
	// An account number is exactly 12 digits, whatever is around them.
	return account.ReplaceAllStringFunc(s, func(digits string) string {
		if len(digits) == 12 {
			return "<account>"
		}
		return digits
	})
}

// scrubIPv4 has to tell addresses from versions such as 17.5.1.2, which look the
// same. A private address or one with a port is always removed. Any other is
// kept only if it is the whole text or comes right after a word like "version".
func scrubIPv4(s string) string {
	var b strings.Builder
	done := 0
	for _, at := range dotted.FindAllStringIndex(s, -1) {
		found := s[at[0]:at[1]]
		host, _, hasPort := strings.Cut(found, ":")
		ip, err := netip.ParseAddr(host)
		if err != nil {
			continue // not four numbers up to 255
		}
		private := ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
		version := found == s || versionWord.MatchString(s[:at[0]])
		if !private && !hasPort && version {
			continue
		}
		b.WriteString(s[done:at[0]])
		b.WriteString("<address>")
		done = at[1]
	}
	b.WriteString(s[done:])
	return b.String()
}

// scrubIPv6 asks the standard library about everything with two colons in it,
// so that times such as 12:34:56 stay.
func scrubIPv6(s string) string {
	var b strings.Builder
	done := 0
	for _, at := range colons.FindAllStringIndex(s, -1) {
		start, end := at[0], at[1]
		// A colon or full stop at either end belongs to the sentence, not to the
		// address, unless it is half of a "::".
		for start < end && (s[start] == '.' || s[start] == ':' && !strings.HasPrefix(s[start:end], "::")) {
			start++
		}
		for start < end && (s[end-1] == '.' || s[end-1] == ':' && !strings.HasSuffix(s[start:end], "::")) {
			end--
		}
		found := s[start:end]
		host := found
		if inner, ok := strings.CutPrefix(found, "["); ok {
			host, _, _ = strings.Cut(inner, "]")
		}
		ip, err := netip.ParseAddr(host)
		// A letter right before or after means it's part of a word, as in std::add.
		if err != nil || ip.IsUnspecified() || partOfWord(s, start-1) || partOfWord(s, end) {
			continue
		}
		b.WriteString(s[done:start])
		b.WriteString("<address>")
		done = end
	}
	b.WriteString(s[done:])
	return b.String()
}

// partOfWord says whether there is a letter or digit at s[i].
func partOfWord(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
