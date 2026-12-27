package eventlog

import (
	"cmp"
	"encoding/json"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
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
	colons = regexp.MustCompile(`[0-9a-fA-F.]*:[0-9a-fA-F.]*:[0-9a-fA-F:.]*`)
	// What closes the brackets around an IPv6 address, with its port.
	closing = regexp.MustCompile(`^\](:\d+)?`)
	// The words that come before an engine's version number.
	versionWord = regexp.MustCompile(`(?i)(version|postgresql|mysql|redis|valkey|mongodb|docdb|aurora)[ :=]*v?$`)

	// An ARN runs to the next space or quote, less any punctuation after it.
	arn = regexp.MustCompile(`\barn:aws[a-z-]*:[^\s"']*[^\s"'.,:;()\[\]]`)
	// Digits, or the whole ID of a server's image, which can have 12 digits in a
	// row and has to survive.
	account = regexp.MustCompile(`\bami-([0-9a-f]{17}|[0-9a-f]{8})\b|\d+`)
	// Organizations are o- and their policies p-, then at least 8 characters.
	organization = regexp.MustCompile(`\b(o-[a-z0-9]{10,32}|p-[a-zA-Z0-9_]{8,128})\b`)
	// Access keys, and the IDs of users and roles that look like them but are
	// longer.
	accessKey = regexp.MustCompile(`\b(AKIA|ASIA|AIDA|AROA)[A-Z0-9]{16,}\b`)
	// The escapes of JSON, Go's %q and URLs, such as \u0027, \n and %22.
	escape = regexp.MustCompile(`\\(u[0-9a-fA-F]{4}|x[0-9a-fA-F]{2}|[abfnrtv])|%[0-9a-fA-F]{2}`)
)

// Scrub takes database addresses, account numbers and these secrets out of a piece of
// text.
func Scrub(s string, secrets ...string) string {
	return prepare(secrets).scrub(s)
}

// secretList is every spelling of the secrets, split by when it has to go.
type secretList struct {
	first, later []string // before and after the addresses
}

// prepare lists every way the secrets may be written, the longest first, so that a
// user name inside a password can't break it up and leave the rest behind.
func prepare(secrets []string) secretList {
	var all []string
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for _, spelling := range spellings(secret) {
			// MongoDB's driver writes host names in lower case.
			all = append(all, spelling, strings.ToLower(spelling))
		}
	}
	slices.SortFunc(all, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	var list secretList
	for _, secret := range slices.Compact(all) {
		// Addresses go before secrets: a user called rds is also a part of every
		// server's address, and taking it out first would leave the rest of the
		// address in. It's the other way round for a secret that only has something
		// like an address inside it, such as pw-10.0.3.7-x.
		if left := scrubAddresses(secret); left != secret && left != "<address>" && left != "<arn>" {
			list.first = append(list.first, secret)
		} else {
			list.later = append(list.later, secret)
		}
	}
	return list
}

// spellings returns a secret as it is, and as it looks after Go's %q, JSON or a
// URL has escaped it.
func spellings(secret string) []string {
	quoted := strconv.Quote(secret)
	ascii := strconv.QuoteToASCII(secret)
	inJSON, _ := json.Marshal(secret) // a string can't fail
	return []string{
		secret,
		quoted[1 : len(quoted)-1],
		ascii[1 : len(ascii)-1],
		string(inJSON[1 : len(inJSON)-1]),
		url.QueryEscape(secret),
		url.PathEscape(secret),
		url.UserPassword("", secret).String()[1:], // without the colon before it
	}
}

func (list secretList) scrub(s string) string {
	if s == "" {
		return s
	}
	s = remove(s, list.first)
	s = scrubAddresses(s)
	s = remove(s, list.later)
	// The other IDs go last, because a password can have 12 digits in it, and
	// then the rest of the password would be left behind.
	return scrubIDs(s)
}

func remove(s string, secrets []string) string {
	for _, secret := range secrets {
		s = strings.ReplaceAll(s, secret, "<removed>")
	}
	return s
}

// pastEscapes runs clean on text that may have been escaped before it got here.
// The 27 in \u002710.0.3.7 belongs to the escape and not to the address, so while
// clean looks, a mark that no pattern takes for part of a word follows every
// escape.
func pastEscapes(s string, clean func(string) string) string {
	mark := '\uE000' // the first of 6,400 that Unicode leaves free
	for strings.ContainsRune(s, mark) {
		mark++ // the text has this one itself and has to keep it
	}
	marked := escape.ReplaceAllString(s, "${0}"+string(mark))
	return strings.ReplaceAll(clean(marked), string(mark), "")
}

// scrubAddresses takes out ARNs, host names and IP addresses.
func scrubAddresses(s string) string {
	found := pastEscapes(s, addresses)
	// Text such as 100%10.0.0.1 only looks escaped, so it gets a second look
	// without the marks.
	if escape.MatchString(s) {
		found = addresses(found)
	}
	return found
}

// scrubIDs takes out account numbers and the other IDs that AWS gives out. It gets
// no second look, which would take the 27 of \u002720270102 for the start of an
// account number.
func scrubIDs(s string) string {
	return pastEscapes(s, ids)
}

func addresses(s string) string {
	s = arn.ReplaceAllString(s, "<arn>") // first, because it's full of colons
	s = hostName.ReplaceAllString(s, "<address>")
	s = ec2Name.ReplaceAllString(s, "<address>")
	s = scrubIPv6(s) // first, because some IPv6 addresses end in an IPv4 one
	return scrubIPv4(s)
}

func ids(s string) string {
	s = organization.ReplaceAllString(s, "<organization>")
	s = accessKey.ReplaceAllString(s, "<key>")
	// An account number is exactly 12 digits, whatever is around them.
	return account.ReplaceAllStringFunc(s, func(found string) string {
		if len(found) == 12 && !strings.HasPrefix(found, "ami-") {
			return "<account>"
		}
		return found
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
		// Only the text right before can hold the word. Looking through all of it
		// for every address would take a long error very long.
		before := s[max(0, at[0]-32):at[0]]
		if !private && !hasPort && (found == s || versionWord.MatchString(before)) {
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
		// The port that went with some brackets can also be the start of the next
		// match, as in [fd00::5]:5432::
		if at[1] <= done {
			continue
		}
		start, end := trimPunctuation(s, max(at[0], done), at[1])
		// In node:fd00::5 the match begins with the de of node, which is no part
		// of the address.
		if partOfWord(s, start-1) {
			start, end = trimPunctuation(s, start+strings.IndexByte(s[start:end], ':')+1, end)
		}
		// And in fd00::5:connection it ends with the c of connection.
		if colon := strings.LastIndexByte(s[start:end], ':'); colon >= 0 && partOfWord(s, end) {
			start, end = trimPunctuation(s, start, start+colon)
		}
		found := s[start:end]
		ip, err := netip.ParseAddr(found)
		// Redis and Valkey write a port with no brackets around the address.
		if port := strings.LastIndexByte(found, ':'); err != nil && port >= 0 {
			ip, err = netip.ParseAddr(found[:port])
		}
		address := err == nil && !ip.IsUnspecified() || twoAddresses(found)
		// A letter right before or after means it's part of a word, as in std::add.
		if !address || partOfWord(s, start-1) || partOfWord(s, end) {
			continue
		}
		// Brackets around the address go with it, and so does a port after them.
		if after := closing.FindString(s[end:]); after != "" && start > 0 && s[start-1] == '[' {
			start, end = start-1, end+len(after)
		}
		b.WriteString(s[done:start])
		b.WriteString("<address>")
		done = end
	}
	b.WriteString(s[done:])
	return b.String()
}

// twoAddresses says whether s is two addresses with a colon between them, which
// is how Go prints a map from one address to another.
func twoAddresses(s string) bool {
	if len(s) > 100 { // longer than any two, and every colon gets tried
		return false
	}
	for i := range len(s) {
		if s[i] != ':' {
			continue
		}
		_, first := netip.ParseAddr(s[:i])
		_, second := netip.ParseAddr(s[i+1:])
		if first == nil && second == nil {
			return true
		}
	}
	return false
}

// trimPunctuation narrows s[start:end]. A colon or full stop at either end
// belongs to the sentence, not to the address, unless it is half of a "::".
func trimPunctuation(s string, start, end int) (int, int) {
	for start < end && (s[start] == '.' || s[start] == ':' && !strings.HasPrefix(s[start:end], "::")) {
		start++
	}
	for start < end && (s[end-1] == '.' || s[end-1] == ':' && !strings.HasSuffix(s[start:end], "::")) {
		end--
	}
	return start, end
}

// partOfWord says whether there is a letter or digit at s[i].
func partOfWord(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
