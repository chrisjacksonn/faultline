package campaign

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// inMemory answers requests without a network, so it works with simulated time.
type inMemory struct{ http.Handler }

func (m inMemory) Do(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w.Result(), nil
}

// With a region in the config, a batch has to write down which server it ran on
// and check its network while it runs.
func TestARunOnAWSSaysWhereItRan(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	config := `{"target":"fake","setup":"default","region":"us-east-1"}`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var network pretendNetwork
	synctest.Test(t, func(t *testing.T) {
		parts := Parts{
			Targets: map[string]core.NewFunc{"fake": fake.New},
			metadata: imds.New(imds.Options{HTTPClient: inMemory{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "300")
				w.Write([]byte("made-up"))
			})}}),
			dial: network.dial,
		}
		var stdout, stderr bytes.Buffer
		if code := Main(context.Background(), parts, []string{"run", "--config", file, "--out", dir}, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, &stderr)
		}
	})
	found, _, err := results.Read(dir)
	if err != nil || len(found) != 1 {
		t.Fatal(len(found), err)
	}
	client := found[0].Run.Client
	if found[0].Outcome != core.Valid || client["server type"] != "made-up" || client["zone"] != "made-up" || client["go"] == "" {
		t.Errorf("outcome %s (%s), client %v", found[0].Outcome, found[0].Reason, client)
	}
	if network.address.Load() != "ssm.us-east-1.amazonaws.com:443" {
		t.Errorf("the network check dialled %v", network.address.Load())
	}
}
