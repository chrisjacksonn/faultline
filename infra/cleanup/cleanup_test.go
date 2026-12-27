package cleanup

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go/encoding/cbor"
)

// overHTTP is AWS on this computer: one parameter of ours, deleted a moment ago
// and still listed. It's there for the functions that make their own clients.
// Everything else is tested without them, so without this nothing would notice
// if the Lambda or the command did something else than the tests.
type overHTTP struct {
	deadline string
	region   string        // that it's in, "" for every one
	behind   time.Duration // AWS's clock, compared to the one of this computer
	regions  []string      // that were asked
	calls    []string
}

func (a *overHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Date", time.Now().Add(-a.behind).UTC().Format(http.TimeFormat))
	// "Credential=KEY/20270102/us-east-2/tagging/aws4_request, ..."
	if scope := strings.Split(r.Header.Get("Authorization"), "/"); len(scope) > 2 {
		a.regions = append(a.regions, scope[2])
	}
	// Every service says in its own way what it's asked.
	_, call, _ := strings.Cut(r.Header.Get("X-Amz-Target"), ".")
	if call == "" {
		call = path.Base(r.URL.Path)
	}
	if action := r.FormValue("Action"); action != "" {
		call = action
	}
	a.calls = append(a.calls, call)
	switch call {
	case "GetResources":
		var tags cbor.List
		for key, value := range map[string]string{"project": "faultline", "stack": "try", "delete-after": a.deadline} {
			tags = append(tags, cbor.Map{"Key": cbor.String(key), "Value": cbor.String(value)})
		}
		things := cbor.List{cbor.Map{
			"ResourceARN": cbor.String("arn:aws:ssm:us-east-2:123456789012:parameter/faultline/try/me"), "Tags": tags,
		}}
		if a.region != "" && a.region != a.regions[len(a.regions)-1] {
			things = nil
		}
		w.Header().Set("Smithy-Protocol", "rpc-v2-cbor")
		w.Write(cbor.Encode(cbor.Map{"ResourceTagMappingList": things}))
	case "ListRoles", "ListInstanceProfiles":
		fmt.Fprintf(w, "<%[1]sResponse><%[1]sResult><IsTruncated>false</IsTruncated></%[1]sResult></%[1]sResponse>", call)
	case "DeleteParameter":
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"__type": "ParameterNotFound"}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"__type": "AccessDeniedException"}`)
	}
}

// listen makes every AWS client in this process talk to a.
func (a *overHTTP) listen(t *testing.T) {
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	none := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(none, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL":                    server.URL,
		"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "false",
		"AWS_CONFIG_FILE":                     none,
		"AWS_SHARED_CREDENTIALS_FILE":         none,
		"AWS_PROFILE":                         "",
		"AWS_REGION":                          "us-east-2",
		"AWS_ACCESS_KEY_ID":                   "pretend",
		"AWS_SECRET_ACCESS_KEY":               "pretend",
		"AWS_SESSION_TOKEN":                   "",
		"AWS_EC2_METADATA_DISABLED":           "true",
	} {
		t.Setenv(name, value)
	}
}

func hoursAgo(n int) string {
	return time.Now().Add(-time.Duration(n) * time.Hour).UTC().Format(time.RFC3339)
}

// The Lambda's only noise is the error that this function returns.
func TestTheLambdaPassesOnWhatWentWrong(t *testing.T) {
	a := &overHTTP{deadline: "next week"}
	a.listen(t)
	if err := DeleteExpired(t.Context(), "us-east-2", io.Discard); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Errorf("a deadline that can't be read, and the run ends with %v", err)
	}

	a.deadline, a.calls = hoursAgo(1), nil
	if err := DeleteExpired(t.Context(), "us-east-2", io.Discard); err != nil {
		t.Error(err)
	}
	if !slices.Contains(a.calls, "DeleteParameter") {
		t.Errorf("never asked to delete anything: %q", a.calls)
	}
}

func TestSweepDeletesWhenItIsToldTo(t *testing.T) {
	a := &overHTTP{deadline: hoursAgo(1)}
	a.listen(t)
	if err := Sweep(t.Context(), nil, io.Discard); err == nil {
		t.Error("no error about something that's an hour past its deadline")
	}
	if slices.Contains(a.calls, "DeleteParameter") {
		t.Error("deletes without being told to")
	}
	var out bytes.Buffer
	if err := Sweep(t.Context(), []string{"--delete-expired"}, &out); err != nil {
		t.Error(err)
	}
	if !slices.Contains(a.calls, "DeleteParameter") {
		t.Errorf("--delete-expired deletes nothing, and says:\n%s", out.String())
	}
}

// The runner says which region its stack is in, whatever its own login says. In
// the wrong one there's nothing to find, and the stack is deleted under a batch.
func TestALeaseIsForItsOwnRegion(t *testing.T) {
	a := &overHTTP{deadline: hoursAgo(-1)}
	a.listen(t)
	lease, err := NewLease(t.Context(), "eu-west-1", "try")
	if err != nil {
		t.Fatal(err)
	}
	if left, err := lease.Left(t.Context()); err != nil || left < 59*time.Minute {
		t.Errorf("got %s and %v", left, err)
	}
	if a.regions[0] != "eu-west-1" {
		t.Errorf("asked about %s", a.regions[0])
	}

	// The cleanup itself has no deadline to move, and neither has a stack without
	// a name.
	for _, stack := range []string{"", "cleanup"} {
		if _, err := NewLease(t.Context(), "eu-west-1", stack); err == nil {
			t.Errorf("a lease for the stack %q", stack)
		}
	}
}

// A laptop whose clock is 5 hours ahead, as after setting it by hand in another
// time zone. AWS refuses the first signature and then the SDK corrects its own by
// the date in the answer, so nobody hears about it. By AWS's clock the stack has 3
// hours left, and a batch is running on it.
func TestAClockThatIsOff(t *testing.T) {
	a := &overHTTP{behind: 5 * time.Hour, deadline: hoursAgo(2)}
	a.listen(t)
	var out bytes.Buffer
	err := Sweep(t.Context(), []string{"--delete-expired"}, &out)
	if slices.Contains(a.calls, "DeleteParameter") {
		t.Errorf("deletes a stack that has 3 hours left, and ends with %v:\n%s", err, out.String())
	}
}

// The first thing to do on AWS is to run faultline sweep and see that it lists
// nothing, in the region you meant. It lists nothing in every other region too, also
// while a stack runs and costs money, so it has to say where it looked.
func TestSweepSaysWhereItLooked(t *testing.T) {
	a := &overHTTP{region: "us-west-2", deadline: hoursAgo(1)}
	a.listen(t)
	for _, args := range [][]string{nil, {"--delete-expired"}} {
		var out bytes.Buffer
		err := Sweep(t.Context(), args, &out)
		if err == nil && !strings.Contains(out.String(), "us-east-2") {
			t.Errorf("%q ends well and doesn't say that it only looked in us-east-2:\n%s", args, out.String())
		}
	}
}
