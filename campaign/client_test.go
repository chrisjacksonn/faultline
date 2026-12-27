package campaign

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/fake"
	"github.com/chrisjacksonn/faultline/internal/results"
)

// metadataService is version 2 of EC2's metadata service: a token first, and
// nothing without it.
func metadataService(t *testing.T, answers map[string]string) *imds.Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", r.Header.Get("X-Aws-Ec2-Metadata-Token-Ttl-Seconds"))
			io.WriteString(w, "token")
		case r.Header.Get("X-Aws-Ec2-Metadata-Token") != "token":
			w.WriteHeader(http.StatusUnauthorized)
		case answers[strings.TrimPrefix(r.URL.Path, "/latest/meta-data/")] != "":
			io.WriteString(w, answers[strings.TrimPrefix(r.URL.Path, "/latest/meta-data/")])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return imds.New(imds.Options{Endpoint: server.URL, ClientEnableState: imds.ClientEnabled})
}

func TestClientInfo(t *testing.T) {
	build := &debug.BuildInfo{Deps: []*debug.Module{
		{Path: "github.com/jackc/pgx/v5", Version: "v5.1.0"},
		{Path: "github.com/redis/go-redis/v9", Version: "v9.2.0"},
		{Path: "example.com/something", Version: "v1.0.0"},
	}}
	server := metadataService(t, map[string]string{
		"instance-type": "t4g.small", "placement/availability-zone": "us-east-1a", "ami-id": "ami-0abc",
	})
	info, err := clientInfo(t.Context(), build, true, server)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"go": runtime.Version(), "pgx": "v5.1.0", "go-redis": "v9.2.0",
		"server type": "t4g.small", "zone": "us-east-1a", "image": "ami-0abc",
	} {
		if info[name] != want {
			t.Errorf("%s is %q, want %q", name, info[name], want)
		}
	}
	if !strings.HasSuffix(info["os"], runtime.GOOS+"/"+runtime.GOARCH) || len(info) != 7 {
		t.Errorf("info is %v", info)
	}

	off, err := clientInfo(t.Context(), build, false, nil)
	if err != nil || off["server type"] != "" || off["pgx"] != "v5.1.0" {
		t.Errorf("away from AWS: %v, %v", off, err)
	}
	if _, err := clientInfo(t.Context(), build, true, metadataService(t, nil)); err == nil {
		t.Error("results on AWS would not say which server they came from")
	}
}

// A driver that moves to a new major version changes its path, and would drop out
// of the results without anyone noticing.
func TestDriversAreTheOnesInGoMod(t *testing.T) {
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for path := range drivers {
		if !strings.Contains(string(mod), "\t"+path+" v") {
			t.Errorf("go.mod has no %s", path)
		}
	}
}

// TestLinuxSaysWhichOneItIs: "linux/arm64" isn't enough to repeat a test, so a result
// also has the name and version of the distribution. Only Linux has this file.
func TestLinuxSaysWhichOneItIs(t *testing.T) {
	t.Parallel()
	release, err := os.ReadFile("/etc/os-release")
	if err != nil {
		t.Skip("this computer has no /etc/os-release")
	}
	_, name, _ := strings.Cut("\n"+string(release), "\nPRETTY_NAME=")
	name, _, _ = strings.Cut(name, "\n")
	name = strings.Trim(name, `"`)
	info, err := clientInfo(t.Context(), nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if name == "" || !strings.HasPrefix(info["os"], name+", linux/") {
		t.Errorf("this is %q, and the result would say %q", name, info["os"])
	}
}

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
