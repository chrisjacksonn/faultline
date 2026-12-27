package awscall

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
)

// TestRefused makes calls with the real SDK to a server on this computer, because the
// SDK wraps every kind of failure in errors of its own.
func TestRefused(t *testing.T) {
	answer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte("<ErrorResponse><Error><Code>Whatever</Code></Error></ErrorResponse>"))
		}
	}
	login := func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
	}
	silence := func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server only notices a hang up after that
		<-r.Context().Done()
	}
	noLogin := func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("no login")
	}
	reset := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.(*net.TCPConn).SetLinger(0) // closing it is a reset now, as if the server had died
		conn.Close()
	}
	for name, c := range map[string]struct {
		server http.HandlerFunc // nil if nothing listens there
		login  aws.CredentialsProviderFunc
		want   string // "" if the command may have worked
	}{
		"wrong state":         {answer(400), login, "AWS refused"},
		"not allowed":         {answer(403), login, "AWS refused"},
		"no such thing":       {answer(404), login, "AWS refused"},
		"too many calls":      {answer(429), login, "AWS refused"},
		"AWS's own fault":     {answer(500), login, ""},
		"unavailable":         {answer(503), login, ""},
		"an unclear answer":   {answer(200), login, ""},
		"the answer is lost":  {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, login, ""},
		"a reset":             {reset, login, ""},
		"no answer in time":   {silence, login, ""},
		"no login":            {answer(200), noLogin, "never sent"},
		"nothing to dial":     {nil, login, "never sent"},
		"nothing but a guess": {nil, noLogin, "never sent"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(c.server)
			defer server.Close()
			if c.server == nil {
				server.Close()
			}
			client := rds.New(rds.Options{Region: "test", BaseEndpoint: &server.URL, Credentials: c.login, Retryer: aws.NopRetryer{}})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := client.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("db")})
			if err == nil {
				t.Fatal("the call worked")
			}
			got := Refused(err)
			if (got != nil) != (c.want != "") || got != nil && !strings.Contains(got.Error(), c.want) {
				t.Errorf("after %v: got %v, want %q", err, got, c.want)
			}
			if got != nil && !errors.Is(got, err) {
				t.Error("the reason got lost")
			}
		})
	}
	if err := Refused(nil); err != nil {
		t.Errorf("a call that worked: %v", err)
	}
}

// A server that can't show that it's AWS doesn't get to see the command. The SDK hangs
// up before it sends anything.
func TestNeverSentToAServerNobodyTrusts(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the command arrived")
	}))
	defer server.Close()
	server.Config.ErrorLog = log.New(io.Discard, "", 0) // it says there that somebody hung up
	client := rds.New(rds.Options{Region: "test", BaseEndpoint: &server.URL, Retryer: aws.NopRetryer{},
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		})})
	_, err := client.RebootDBInstance(t.Context(), &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("db")})
	if got := Refused(err); got == nil || !strings.Contains(got.Error(), "never sent") {
		t.Errorf("after %v: got %v", err, got)
	}
}
