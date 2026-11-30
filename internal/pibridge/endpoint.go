package pibridge

import "strings"

// pipePrefix is the local named-pipe namespace Phi owns on Windows. Remote
// pipe hosts are never dialed: the prefix names a local pipe only, mirroring
// Phi's own pipePrefix in internal/pibridge/endpoint_windows.go.
const pipePrefix = `\\.\pipe\phi-pi-`

// parseEndpoint splits a provisioned bridge target into its transport and
// address. Phi publishes every endpoint in "unix:<name>" form: a filesystem
// socket path on Unix, a local named-pipe path on Windows. Only those two
// shapes are legitimate, so a stray value can never send the token off-host.
func parseEndpoint(target string) (network, addr string, ok bool) {
	rest, found := strings.CutPrefix(target, "unix:")
	if !found {
		return "", "", false
	}
	if strings.HasPrefix(rest, "/") {
		return "unix", rest, true
	}
	if strings.HasPrefix(rest, pipePrefix) {
		return "pipe", rest, true
	}
	return "", "", false
}
