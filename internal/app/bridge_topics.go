package app

import (
	"psi/internal/agent"
	"psi/internal/pibridge"
)

// handleTopic admits one checked topic batch. A duplicate is acked without a
// second injection. Every other delivery is rechecked against the current
// binding, then admitted through the same guarded host path as a user prompt.
func (h *bridgeHandler) handleTopic(delivery pibridge.SyncboardTopicDelivery, runBusy bool) {

	if h == nil || h.r == nil || h.r.bridge == nil {
		return
	}
	if delivery.Duplicate {
		h.r.bridge.AckSyncboardTopic(delivery)
		return
	}
	if !h.r.bridge.TopicDeliveryAllowed(delivery) {
		return
	}
	if h.r.store == nil || h.r.store.WriteError() != nil || h.r.state == StateStorageBlocked {
		return
	}
	if h.compact != nil || h.reload != nil || len(h.r.recovery) > 0 {
		return
	}
	input := agent.UserInput{Content: string(delivery.Value), Display: string(delivery.Value)}
	if runBusy {
		if h.activeLoop == nil {
			return
		}
		h.activeLoop.SteerContent(input)
		h.r.bumpContextRev()
		h.r.bridge.AckSyncboardTopic(delivery)
		h.r.syncBridge()
		return
	}
	if h.queuedInputs() > 0 || h.startInput == nil {
		return
	}
	if admitted, _ := h.startInput(input, "", false); !admitted {
		return
	}
	h.r.bridge.AckSyncboardTopic(delivery)
}
