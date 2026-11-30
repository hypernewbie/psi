//go:build !windows

package pibridge

import (
	"context"
	"fmt"
	"net"
)

// dialEndpoint connects to a provisioned bridge target. Named-pipe targets
// only exist on Windows; anything else is refused before dialing.
func dialEndpoint(ctx context.Context, target string) (net.Conn, error) {
	network, addr, ok := parseEndpoint(target)
	if !ok || network != "unix" {
		return nil, fmt.Errorf("pibridge: unsupported bridge endpoint")
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", addr)
}
