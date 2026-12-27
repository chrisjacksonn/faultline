// Package awscall says what became of a crash command that was sent to AWS. A
// command that may have worked has to be proven, and one that certainly didn't isn't
// worth waiting for, so every target needs the same answer.
package awscall

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
)

// Refused takes what a call returned, and returns an error if the command certainly
// didn't work: AWS turned it down, or it never left this computer. After a timeout,
// a broken connection or a fault of AWS's own it may still happen, so that's nil.
func Refused(err error) error {
	if err == nil {
		return nil
	}
	status := 0 // of the answer. The SDK says 0 too if none came
	var answer interface{ HTTPStatusCode() int }
	if errors.As(err, &answer) {
		status = answer.HTTPStatusCode()
	}
	switch {
	case status >= 400 && status < 500:
		return fmt.Errorf("AWS refused: %w", err)
	case status == 0 && unsent(err):
		return fmt.Errorf("the command was never sent: %w", err)
	}
	return nil
}

// unsent says whether a call that got no answer failed before any of it could have
// left this computer.
func unsent(err error) bool {
	var network *net.OpError
	if errors.As(err, &network) && network.Op == "dial" {
		return true
	}
	var untrusted *tls.CertificateVerificationError
	if errors.As(err, &untrusted) {
		return true // it hangs up before it sends anything
	}
	// Otherwise it can only have arrived if it broke while it was being sent, or ran
	// out of time. Anything else, such as a missing login, comes before that.
	var sending interface{ ConnectionError() bool }
	return !errors.As(err, &sending) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}
