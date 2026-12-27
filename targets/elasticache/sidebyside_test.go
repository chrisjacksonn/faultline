package elasticache_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/targets/elasticache"
)

// account is an AWS account on this computer. It takes every crash command, and
// tells the test about it before it answers.
type account struct {
	crash  func()
	refuse string // the error it turns a failover down with, if any

	mu   sync.Mutex
	sent []time.Time
}

func (a *account) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const group = `<DescribeReplicationGroupsResponse><DescribeReplicationGroupsResult><ReplicationGroups><ReplicationGroup><Status>available</Status></ReplicationGroup></ReplicationGroups></DescribeReplicationGroupsResult></DescribeReplicationGroupsResponse>`
	switch call := r.Method + " " + r.URL.Path + " " + r.FormValue("Action"); call {
	case "POST / DescribeReplicationGroups":
		io.WriteString(w, group)
	case "POST / TestFailover":
		if a.refuse != "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `<ErrorResponse><Error><Code>%s</Code></Error></ErrorResponse>`, a.refuse)
			return
		}
		a.take()
		io.WriteString(w, `<TestFailoverResponse><TestFailoverResult/></TestFailoverResponse>`)
	case "POST /experiments ":
		a.take()
		io.WriteString(w, `{"experiment": {"id": "e1"}}`)
	case "GET /experiments ":
		// FIS lists an experiment as soon as it exists.
		var list struct {
			Experiments []map[string]any `json:"experiments"`
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, at := range a.sent {
			list.Experiments = append(list.Experiments, map[string]any{"id": "e1", "creationTime": float64(at.UnixMilli()) / 1000})
		}
		json.NewEncoder(w).Encode(list)
	default:
		http.Error(w, "no such call: "+call, http.StatusNotImplemented)
	}
}

func (a *account) take() {
	a.mu.Lock()
	a.sent = append(a.sent, time.Now())
	a.mu.Unlock()
	a.crash()
}

func (a *account) commands() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sent)
}

// sideBySide returns the same crash for two clusters. On the runner each has a
// process of its own, and all they share is the state folder. ElastiCache talks to
// the pretended account here, and nothing can get out of this computer.
func sideBySide(t *testing.T, a *account, crash core.CrashType) (one, other core.Injector) {
	t.Helper()
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL":                    server.URL,
		"AWS_ENDPOINT_URL_ELASTICACHE":        server.URL,
		"AWS_ENDPOINT_URL_FIS":                server.URL,
		"AWS_ENDPOINT_URL_CLOUDTRAIL":         server.URL,
		"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "false",
		"AWS_ACCESS_KEY_ID":                   "test",
		"AWS_SECRET_ACCESS_KEY":               "test",
		"AWS_SESSION_TOKEN":                   "",
		"AWS_PROFILE":                         "",
		"AWS_CONFIG_FILE":                     "/dev/null",
		"AWS_SHARED_CREDENTIALS_FILE":         "/dev/null",
		"AWS_EC2_METADATA_DISABLED":           "true",
		"HTTPS_PROXY":                         "http://127.0.0.1:1", // nothing listens there
	} {
		t.Setenv(name, value)
	}
	state := t.TempDir()
	cluster := func(name string) core.Injector {
		target, injectors, err := elasticache.New(t.Context(), core.Config{
			Setup: "valkey", Region: "nowhere-1", StateDir: state, IDs: map[string]string{"group": name},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { target.Close() })
		return injectors[crash]
	}
	return cluster("one"), cluster("other")
}

// Two clusters want the last crash of the day, and the second one asks while the
// first is still waiting for AWS's answer. Only one of them may send it.
func TestTwoClustersCannotBothHaveTheLastCrash(t *testing.T) {
	for crash, aDay := range map[core.CrashType]int{core.Failover: 15, core.PowerCut: 20} {
		t.Run(string(crash), func(t *testing.T) {
			a := &account{crash: func() {}}
			one, other := sideBySide(t, a, crash)
			for n := 1; n < aDay; n++ {
				if err := one.Fire(t.Context()); err != nil {
					t.Fatalf("crash %d: %v", n, err)
				}
			}
			arrived, answer := make(chan struct{}, 2), make(chan struct{})
			a.crash = func() { arrived <- struct{}{}; <-answer }
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- one.Fire(context.Background()) }()
			select {
			case <-arrived:
			case err := <-first:
				t.Fatalf("the last crash of the day wasn't sent: %v", err)
			}
			go func() { second <- other.Fire(context.Background()) }()
			select {
			case <-arrived: // that's one too many
			case err := <-second:
				second <- err
			case <-time.After(3 * time.Second): // it waits for the first one, which is fine too
			}
			close(answer)
			if err := <-first; err != nil {
				t.Errorf("the last crash of the day: %v", err)
			}
			if err := <-second; !errors.Is(err, core.ErrLimit) {
				t.Errorf("the one after it got %v, want ErrLimit", err)
			}
			if n := a.commands(); n > aDay {
				t.Errorf("%d crash commands were sent, and AWS allows %d a day", n, aDay)
			}
		})
	}
}

// These are the names of the errors that a failover gets when it comes too early, and of
// two that no second try would help with. The tool goes by what the real SDK makes of them.
func TestTooEarlyForAFailover(t *testing.T) {
	a := &account{}
	one, _ := sideBySide(t, a, core.Failover)
	for code, early := range map[string]bool{
		"InvalidReplicationGroupState": true, "InvalidCacheClusterState": true, "TestFailoverNotAvailableFault": true,
		"ReplicationGroupNotFoundFault": false, "AccessDenied": false,
	} {
		a.refuse = code
		if err := one.Fire(t.Context()); (err == nil) != early {
			t.Errorf("AWS says %s, and Fire says %v", code, err)
		}
	}
}

// While one cluster waits for the answer to its power cut, another one gets ready and
// sees that power cut in FIS's list. It's still one power cut, and not two.
func TestAPowerCutIsCountedOnce(t *testing.T) {
	const aDay = 20
	a := &account{}
	one, other := sideBySide(t, a, core.PowerCut)
	ready := make(chan error, 1)
	a.crash = func() {
		go func() { ready <- other.Prepare(context.Background()) }()
		select {
		case err := <-ready:
			ready <- err
		case <-time.After(3 * time.Second): // it waits for the first one, which is fine too
		}
	}
	if err := one.Fire(t.Context()); err != nil {
		t.Fatal(err)
	}
	// There are no nodes here to find a primary on, but it counts before it looks.
	if err := <-ready; err == nil || errors.Is(err, core.ErrLimit) {
		t.Fatalf("Prepare: %v", err)
	}
	a.crash = func() {}
	for n := 2; n <= aDay; n++ {
		if err := one.Fire(t.Context()); err != nil {
			t.Fatalf("power cut %d of the %d that AWS allows: %v", n, aDay, err)
		}
	}
}
