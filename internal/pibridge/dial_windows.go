//go:build windows

package pibridge

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
)

// dialEndpoint connects to a provisioned bridge target. Pipe targets reach
// winio verbatim: the backslashes in \\.\pipe\... are the address, not
// slashes to normalize.
func dialEndpoint(ctx context.Context, target string) (net.Conn, error) {
	network, addr, ok := parseEndpoint(target)
	if !ok {
		return nil, fmt.Errorf("pibridge: unsupported bridge endpoint")
	}
	if network == "pipe" {
		return winio.DialPipeContext(ctx, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", addr)
}
