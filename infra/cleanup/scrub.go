package cleanup

import (
	"errors"
	"regexp"
)

// AWS puts the account number in ARNs, error messages and some names. None of
// that belongs in output that may be published.
var accountNumber = regexp.MustCompile(`\b[0-9]{12}\b`)

func scrub(s string) string { return accountNumber.ReplaceAllString(s, "************") }

// scrubbed is err with no account numbers in its message.
func scrubbed(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(scrub(err.Error()))
}
