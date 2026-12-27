// Package rdsca has the certificates that Aurora, RDS and DocumentDB servers are
// signed with. Computers don't trust them by default. ElastiCache and MemoryDB
// use certificates that computers already trust, so they don't need this.
package rdsca

import (
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"net"
)

// From https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem, which
// covers every region.
//
//go:embed global-bundle.pem
var bundle []byte

// Config checks that the server is the one at endpoint, which is host:port, and
// that Amazon signed its certificate.
func Config(endpoint string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(bundle)
	return &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}, nil
}
