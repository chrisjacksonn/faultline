package docdb

import (
	"testing"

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
