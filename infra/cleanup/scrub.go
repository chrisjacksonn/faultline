package cleanup

import (
	"errors"
	"regexp"
)

// AWS puts the account number in ARNs, error messages and some names. A refusal begins
// with who is logged in, and that can be a person's name. So can the folder that a login
// was looked for in. When a rule of the organization refuses a call, the error names the
// organization (o-) and its policy (p-) as well. None of that belongs in output that may be
// published.
var private = regexp.MustCompile(`\b([0-9]{12}|o-[a-z0-9]{10,32}|p-[a-zA-Z0-9_]{8,128})\b|\b(user|assumed-role|federated-user)/[^\s"']+|/(Users|home)/[^\s/"']+`)

func scrub(s string) string { return private.ReplaceAllString(s, "************") }

// scrubbed is err with nothing private in its message.
func scrubbed(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(scrub(err.Error()))
}
