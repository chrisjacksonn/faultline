package campaign

import (
	"context"
	"net"
)

type dialer func(ctx context.Context, network, address string) (net.Conn, error)

// networkCheck returns the check of the tool's own network for Job.Reachable.
// Off AWS there's nothing to check. On AWS it opens a TCP connection to the
// region's Systems Manager, which isn't the database and which the server needs
// anyway. It sends nothing, so it's cheap, and checks may overlap.
func networkCheck(region string, dial dialer) func(context.Context) error {
	if region == "" {
		return nil
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	address := "ssm." + region + ".amazonaws.com:443"
	return func(ctx context.Context) error {
		conn, err := dial(ctx, "tcp", address)
		if err != nil {
			return err
		}
		return conn.Close()
	}
}
