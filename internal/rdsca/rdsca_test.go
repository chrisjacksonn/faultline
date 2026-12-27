package rdsca

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"
)

func TestBundle(t *testing.T) {
	n := 0
	for rest := bundle; ; n++ {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if !cert.IsCA {
			t.Errorf("%s isn't a certificate authority", cert.Subject)
		}
		if time.Now().After(cert.NotAfter) {
			t.Logf("%s ran out on %s, download the bundle again", cert.Subject, cert.NotAfter)
		}
	}
	if n < 100 {
		t.Errorf("the bundle has %d certificates, expected more than 100", n)
	}

	cfg, err := Config("db.example.com:5432")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerName != "db.example.com" || cfg.InsecureSkipVerify {
		t.Errorf("got server name %q, skip verify %v", cfg.ServerName, cfg.InsecureSkipVerify)
	}
	if _, err := Config("no-port"); err == nil {
		t.Error("an endpoint without a port was accepted")
	}
}
