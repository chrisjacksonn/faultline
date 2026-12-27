package mysql

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
)

func TestFailover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		start := time.Now()
		note, err := crash(t, &failover{t: p.target()})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(note, "moved to another server") || !strings.Contains(note, "Multi-AZ instance failover completed") {
			t.Errorf("note: %s", note)
		}
		if took := time.Since(start); took < 70*time.Second || took > 80*time.Second {
			t.Errorf("proof took %s, though the event came after 70s", took)
		}
		if _, once := p.retryer.(aws.NopRetryer); p.reboots != 1 || !once {
			t.Errorf("sent %d reboots with retryer %T", p.reboots, p.retryer)
		}
	})
}

func TestFailoverWithoutEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		p.completeAfter = 0
		// An event left from an earlier failover says nothing about this one.
		p.event(0, "Multi-AZ instance failover completed")
		p.event(0, "Abandoning user requested failover since a failover recently occurred")
		note, err := crash(t, &failover{t: p.target()})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(note, "no event") {
			t.Errorf("note: %s", note)
		}
	})
}

func TestAbandonedFailover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		p.abandon = true
		start := time.Now()
		_, err := crash(t, &failover{t: p.target()})
		if err == nil || !strings.Contains(err.Error(), "abandoned") {
			t.Fatalf("got %v", err)
		}
		if took := time.Since(start); took > 15*time.Second {
			t.Errorf("it took %s to say so", took)
		}
	})
}

// The reboot goes ahead even though AWS's answer is lost.
func TestAnswerThatNeverComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		p.hang, p.completeAfter = true, 0
		start := time.Now()
		if _, err := crash(t, &failover{t: p.target()}); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > 3*time.Minute {
			t.Errorf("proof took %s", took)
		}
	})
}

// Neither the address nor a young server proves anything without the other,
// and nor does an event.
func TestNoProof(t *testing.T) {
	for name, after := range map[string]func(*pretend){
		"a restart where it was": func(p *pretend) {
			time.Sleep(10 * time.Second)
			p.started = time.Now()
		},
		"a server that was up before": func(p *pretend) { p.ip = "second" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				p.moveAfter = 0
				f := &failover{t: p.target()}
				if err := f.Prepare(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := f.Fire(t.Context()); err != nil {
					t.Fatal(err)
				}
				after(p)
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
				defer cancel()
				if note, err := f.Proof(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("got %q and %v", note, err)
				}
			})
		})
	}
}

func TestCallsThatFailNowAndThen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		f := &failover{t: p.target()}
		if err := f.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
		p.failEvery = 2
		if err := f.Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
		defer cancel()
		note, err := f.Proof(ctx)
		if err != nil || !strings.Contains(note, "completed") {
			t.Errorf("got %q and %v", note, err)
		}
	})
}

// Being locked out looks like downtime that never ends, so it has to end the
// run instead.
func TestBlockedByMySQL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		f := &failover{t: p.target()}
		if err := f.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.t.look = func(context.Context) (string, time.Duration, error) { return "", 0, errBlocked }
		start := time.Now()
		if _, err := f.Proof(t.Context()); !errors.Is(err, errBlocked) || time.Since(start) > 0 {
			t.Errorf("got %v after %s", err, time.Since(start))
		}
	})
}

func TestPrepareNeedsAStandby(t *testing.T) {
	for name, break_ := range map[string]func(*pretend){
		"busy":       func(p *pretend) { p.inst.DBInstanceStatus = aws.String("backing-up") },
		"single":     func(p *pretend) { p.inst.MultiAZ = aws.Bool(false) },
		"no standby": func(p *pretend) { p.inst.SecondaryAvailabilityZone = nil },
	} {
		p := newPretend()
		break_(p)
		if err := (&failover{t: p.target()}).Prepare(t.Context()); err == nil {
			t.Errorf("%s: Prepare was happy", name)
		}
	}
}

// This one uses the real SDK against a server on this computer, to count what
// it sends.
func TestRebootIsSentOnce(t *testing.T) {
	for status, refused := range map[int]bool{
		http.StatusBadRequest:          true,
		http.StatusForbidden:           true,
		http.StatusInternalServerError: false,
		http.StatusServiceUnavailable:  false,
	} {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(status)
			w.Write([]byte("<ErrorResponse><Error><Code>Whatever</Code></Error></ErrorResponse>"))
		}))
		client := rds.New(rds.Options{
			Region:       "us-east-2",
			BaseEndpoint: aws.String(server.URL),
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
			}),
		})
		err := (&failover{t: &target{aws: client, instanceID: "faultline-mysql"}}).Fire(t.Context())
		server.Close()
		if requests != 1 {
			t.Errorf("status %d: sent %d requests", status, requests)
		}
		if (err != nil) != refused {
			t.Errorf("status %d: Fire said %v", status, err)
		}
	}
}
