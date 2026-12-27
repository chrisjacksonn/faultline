package cleanup

// Nothing that's printed, logged or returned may hold an account number or a person's name.

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/smithy-go"
)

// What the Lambda logs and what faultline sweep prints may be published. AWS puts the
// account number in names and in every refusal, and a refusal begins with who is logged
// in. This one also names the organization and its policy, as in the AWS Organizations guide.
func TestNothingPrivateIsPrinted(t *testing.T) {
	refusal := &smithy.GenericAPIError{Code: "AccessDenied",
		Message: "User: arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_ExamplePermissionSet_0123456789abcdef/example-user-1 " +
			"is not authorized to perform: ssm:DeleteParameter with an explicit deny in a service control policy: " +
			"arn:aws:organizations::123456789012:policy/o-exampleorgid/service_control_policy/p-examplepolicyid123"}
	for name, c := range map[string]struct {
		fail     map[string][]error
		deadline time.Duration
		says     string // what the output or the error has to have in it, so that it's the right one
	}{
		"deleting something":             {nil, -time.Hour, "deleting ssm:parameter"},
		"something that won't go yet":    {map[string][]error{"DeleteParameter": {refusal}}, -time.Hour, "not yet: ssm:parameter"},
		"something overdue":              {map[string][]error{"DeleteParameter": slices.Repeat([]error{refusal}, 100)}, -3 * time.Hour, "is overdue"},
		"a list that's refused":          {map[string][]error{"GetResources": {refusal, refusal}}, -time.Hour, "listing tagged resources"},
		"a deadline that makes no sense": {nil, 48 * time.Hour, "more than a day away"},
	} {
		for command, run := range map[string]func(context.Context, *clients, *strings.Builder) error{
			"the Lambda": func(ctx context.Context, c *clients, out *strings.Builder) error {
				_, err := deleteExpired(ctx, c, out)
				return err
			},
			"sweep": func(ctx context.Context, c *clients, out *strings.Builder) error { return sweep(ctx, c, true, out) },
		} {
			t.Run(command+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := &fake{fail: map[string][]error{}}
					for method, errs := range c.fail {
						f.fail[method] = errs
					}
					f.make("ssm:parameter", "/faultline/aurora/123456789012", "aurora", from(c.deadline))
					var out strings.Builder
					err := run(t.Context(), f.clients(), &out)
					printed := fmt.Sprintf("%s%v", out.String(), err)
					if !strings.Contains(printed, c.says) {
						t.Errorf("this isn't about %q any more:\n%s", c.says, printed)
					}
					for _, private := range []string{"123456789012", "example-user-1", "exampleorgid", "examplepolicyid123"} {
						if strings.Contains(printed, private) {
							t.Errorf("%s is in it:\n%s", private, printed)
						}
					}
				})
			})
		}
	}
}

// There are other kinds of login too, and the rest of the refusal is needed to fix it.
func TestARefusalKeepsWhatItIsAbout(t *testing.T) {
	const about = " is not authorized to perform: rds:DeleteDBCluster on resource: arn:aws:rds:us-east-1:************:cluster:faultline-aurora"
	for _, who := range []string{"iam::123456789012:user/mateojackson", "iam::123456789012:user/some/path/mateojackson", "sts::123456789012:federated-user/mateojackson"} {
		said := strings.ReplaceAll("User: arn:aws:"+who+about, "************", "123456789012")
		if got, want := scrub(said), "User: arn:aws:"+who[:5]+"************:************"+about; got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// With some kinds of login, the error for somebody who isn't logged in has their home folder
// in it.
func TestNoHomeFolderIsPrinted(t *testing.T) {
	const said = "failed to read cached SSO token file, open %s/.aws/sso/cache/0123abcd.json: no such file or directory"
	for _, homes := range []string{"Users", "home"} { // on a Mac and on Linux
		if got, want := scrub(fmt.Sprintf(said, "/"+homes+"/mateojackson")), fmt.Sprintf(said, "************"); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// Without --delete-expired, the error is about what it found.
func TestNoAccountNumberIsPrintedByLooking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		f.make("ssm:parameter", "/faultline/aurora/123456789012", "aurora", from(48*time.Hour))
		var out strings.Builder
		err := sweep(t.Context(), f.clients(), false, &out)
		if err == nil || !strings.Contains(err.Error(), "more than a day away") {
			t.Errorf("got %v", err)
		}
		if printed := fmt.Sprintf("%s%v", out.String(), err); strings.Contains(printed, "123456789012") {
			t.Errorf("there's an account number in it:\n%s", printed)
		}
	})
}

// AWS puts the number in its refusals, and a name can hold it too.
func TestLeaseErrorsHaveNoAccountNumber(t *testing.T) {
	for name, spoil := range map[string]func(f *fake){
		// AWS names the role that was refused.
		"it may not list": func(f *fake) {
			f.fail = map[string][]error{"GetResources": {&smithy.GenericAPIError{Code: "AccessDeniedException",
				Message: "User: arn:aws:sts::123456789012:assumed-role/faultline-aurora-runner/i-0123456789abcdef0 is not authorized to perform: tag:GetResources"}}}
		},
		"a bucket's deadline can't be read": func(f *fake) {
			f.make("s3:bucket", "faultline-aurora-123456789012", "aurora", "tomorrow")
		},
		"a bucket's deadline is too far away": func(f *fake) {
			f.make("s3:bucket", "faultline-aurora-123456789012", "aurora", from(48*time.Hour))
		},
	} {
		for call, ask := range map[string]func(l *lease) error{
			"Extend": func(l *lease) error { return l.Extend(context.Background(), time.Now().Add(4*time.Hour)) },
			"Left":   func(l *lease) error { _, err := l.Left(context.Background()); return err },
		} {
			t.Run(call+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := &fake{}
					f.make("rds:db", "faultline-aurora-1", "aurora", from(time.Hour))
					spoil(f)
					err := ask(&lease{clients: f.clients(), stack: "aurora"})
					if err == nil {
						t.Fatal("no error")
					}
					if strings.Contains(err.Error(), "123456789012") {
						t.Errorf("the error has an account number: %v", err)
					}
				})
			})
		}
	}
}

// A login that uses a role names the role's ARN when it can't be loaded, and
// faultline sweep prints that before it has made a single call.
func TestALoginErrorHasNoAccountNumber(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config")
	err := os.WriteFile(config, []byte(`[profile work]
region = us-east-1
role_arn = arn:aws:iam::123456789012:role/work
source_profile = renamed
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"AWS_CONFIG_FILE":             config,
		"AWS_SHARED_CREDENTIALS_FILE": config,
		"AWS_PROFILE":                 "work",
		"AWS_ACCESS_KEY_ID":           "",
		"AWS_SECRET_ACCESS_KEY":       "",
		// If this login ever works, nothing may leave this computer.
		"AWS_ENDPOINT_URL":          "http://127.0.0.1:1",
		"AWS_EC2_METADATA_DISABLED": "true",
	} {
		t.Setenv(name, value)
	}

	_, lease := NewLease(t.Context(), "us-east-1", "aurora")
	for name, err := range map[string]error{
		"Sweep":         Sweep(t.Context(), nil, io.Discard),
		"DeleteExpired": DeleteExpired(t.Context(), "us-east-1", io.Discard),
		"NewLease":      lease,
	} {
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		if strings.Contains(err.Error(), "123456789012") {
			t.Errorf("%s: the error has an account number: %v", name, err)
		}
	}
}
