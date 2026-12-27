// Package rdsca has the certificates that Aurora, RDS and DocumentDB servers are
// signed with. Computers don't trust them by default. ElastiCache and MemoryDB
// use certificates that computers already trust, so they don't need this.
package rdsca

import (
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"net"
	"sync"
)

// From https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem, which
// covers every region.
//
//go:embed global-bundle.pem
var bundle []byte

// pool is made once. Reading all the certificates takes a few milliseconds, and the
// MongoDB driver wants a new config for every login, when each one counts as downtime.
var pool = sync.OnceValue(func() *x509.CertPool {
	p := x509.NewCertPool()
	p.AppendCertsFromPEM(bundle)
	return p
})

// Config checks that the server is the one at endpoint, which is host:port, and
// that Amazon signed its certificate.
func Config(endpoint string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, err
	}
	return &tls.Config{RootCAs: pool(), ServerName: host, MinVersion: tls.VersionTLS12}, nil
}
