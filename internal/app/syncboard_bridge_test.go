//go:build !windows

package app

import (
	"strings"
	"testing"

	pibridgepb "psi/internal/pibridge/pb"
)

func TestTopicTools(t *testing.T) {
	r := testRuntime(t)
	if len(r.syncboardTools()) != 0 {
		t.Fatal("topic tools advertised without a bridge")
	}
	f, _ := startBridgeRuntime(t, r)
	// A forwarded request proves the client processed Accepted.
	f.inject <- &pibridgepb.PhiToPi{Payload: &pibridgepb.PhiToPi_ModelsRequest{
		ModelsRequest: &pibridgepb.ModelsRequest{RequestId: "topic-ready"},
	}}
	nextRequest(t, r.bridge)
	defs := r.syncboardTools()
	if len(defs) != 2 || defs[0].Name != "syncboard_publish" || defs[1].Name != "syncboard_subscribe" {
		t.Fatalf("negotiated tools = %+v", defs)
	}
	if !strings.Contains(defs[0].Description, "unknown outcome") || !strings.Contains(defs[1].Description, "untrusted data") {
		t.Fatal("missing topic safety guidance")
	}
}
