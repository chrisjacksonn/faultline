package campaign

import (
	"cmp"
	"net"
	"slices"
	"strings"

	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// secretsOf lists what must never be written down or printed. The host is listed
// without its port too, because errors often name it that way.
func secretsOf(cfg core.Config) []string {
	host, _, _ := net.SplitHostPort(cfg.Endpoint)
	all := []string{cfg.Endpoint, host, cfg.User, cfg.Password}
	// Longest first, so that a user name inside a password can't break it up.
	slices.SortFunc(all, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return slices.DeleteFunc(all, func(s string) bool { return s == "" })
}

// hidden is an error with its secrets taken out. errors.Is still sees through it.
type hidden struct {
	text string
	err  error
}

func (h hidden) Error() string { return h.text }
func (h hidden) Unwrap() error { return h.err }

// hideSecrets cleans an error before it's printed. Drivers put addresses and user
// names in their errors, and the log isn't the only place those end up.
func hideSecrets(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, s := range secrets {
		text = strings.ReplaceAll(text, s, "<removed>")
	}
	return hidden{eventlog.Scrub(text), err}
}
