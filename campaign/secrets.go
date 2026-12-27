package campaign

import (
	"net"
	"slices"

	"github.com/chrisjacksonn/faultline/eventlog"
	"github.com/chrisjacksonn/faultline/internal/core"
)

// secretsOf lists what must never be written down or printed. The host is listed
// without its port too, because errors often name it that way.
func secretsOf(cfg core.Config) []string {
	host, _, _ := net.SplitHostPort(cfg.Endpoint)
	all := []string{cfg.Endpoint, host, cfg.User, cfg.Password}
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
	return hidden{eventlog.Scrub(err.Error(), secrets...), err}
}
