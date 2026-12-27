package docdb

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

func TestClientOptions(t *testing.T) {
	o, err := clientOptions(core.Config{Region: "us-west-2", Endpoint: "cluster.example:27017", TLS: true})
	if err != nil {
		t.Fatal(err)
	}
	if o.RetryWrites == nil || *o.RetryWrites || o.RetryReads == nil || *o.RetryReads {
		t.Error("retries have to be written out as off")
	}
	if o.ReplicaSet == nil || *o.ReplicaSet != "rs0" || o.Direct != nil {
		t.Error("on AWS it connects as the replica set rs0, never directly")
	}
	if o.WriteConcern.W != "majority" || *o.HeartbeatInterval != heartbeat {
		t.Error("wrong write concern or heartbeat")
	}
	if o.TLSConfig == nil || o.TLSConfig.ServerName != "" || o.TLSConfig.RootCAs == nil {
		t.Error("TLS has to trust Amazon and check each instance by its own name")
	}
	if err := o.Validate(); err != nil {
		t.Error(err)
	}

	o, err = clientOptions(core.Config{Endpoint: "127.0.0.1:27017"})
	if err != nil {
		t.Fatal(err)
	}
	if o.ReplicaSet != nil || o.Direct == nil || !*o.Direct {
		t.Error("off AWS it connects to the one server")
	}
}

// When the database is back, 19 writers log in at once, and the time until they
// write again counts as downtime. Reading all of Amazon's certificates is about a
// quarter of what one login costs our own processor. The writers run on a small
// server, so that has to happen once, as it does for Aurora and MySQL.
func TestAnAttemptDoesntReadTheCertificatesAgain(t *testing.T) {
	made, _, err := New(t.Context(), core.Config{Target: "docdb", Setup: "default", Endpoint: "127.0.0.1:27017", TLS: true})
	if err != nil {
		t.Fatal(err)
	}
	target := made.(*target)
	o, err := target.options() // the first one may still read them
	if err != nil {
		t.Fatal(err)
	}
	if o.TLSConfig == nil || o.TLSConfig.RootCAs == nil {
		t.Fatal("no certificates to trust")
	}
	if n := testing.AllocsPerRun(10, func() { _, _ = target.options() }); n > 500 {
		t.Errorf("the options for one attempt take %.0f allocations, so it read all the certificates again", n)
	}
}

// strangers is the pretend cluster behind a certificate that Amazon didn't sign.
type strangers struct {
	*cluster
	cert tls.Certificate
}

func (s strangers) DialContext(_ context.Context, _, address string) (net.Conn, error) {
	if address == clusterEndpoint {
		address = instanceA
	}
	here, there := net.Pipe()
	go s.serve(address, tls.Server(there, &tls.Config{Certificates: []tls.Certificate{s.cert}}))
	return here, nil
}

// Whoever can't show Amazon's certificate isn't the database, and must not get a login
// or any writes.
func TestAStrangersCertificateIsRefused(t *testing.T) {
	server := httptest.NewUnstartedServer(nil)
	server.StartTLS()
	defer server.Close()
	db := newCluster(t)
	target := onCluster(db)
	target.cfg.TLS = true
	target.dialer = strangers{db, server.TLS.Certificates[0]}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := target.Open(ctx)
	if err == nil {
		s.Close()
		t.Fatal("connected to a stranger")
	}
	if !strings.Contains(err.Error(), "certificate") {
		t.Errorf("it failed for another reason: %v", err)
	}
}
