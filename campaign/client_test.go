package campaign

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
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
