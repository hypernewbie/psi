package pibridge

import (
	"bytes"
	"context"
	"testing"

	pibridgepb "psi/internal/pibridge/pb"
)

func topicClient() *Client {
	return &Client{
		topicDeliveries: make(chan SyncboardTopicDelivery, 16),
		topicSeen:       make(map[string]struct{}),
	}
}

func TestTopicToolAdmissionRequiresBothCapabilities(t *testing.T) {
	c := topicClient()
	c.setCaps(map[string]bool{capSyncboard: true, capSyncboardTopics: true})
	if !c.SyncboardTopicsAccepted() {
		t.Fatal("complete negotiation did not expose topic tools")
	}
	for _, only := range []string{capSyncboard, capSyncboardTopics} {
		c.setCaps(map[string]bool{only: true})
		if c.SyncboardTopicsAccepted() {
			t.Fatalf("%s alone exposed topic tools", only)
		}
		for _, op := range []pibridgepb.SyncboardOperation{
			pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_UPSERT,
			pibridgepb.SyncboardOperation_SYNCBOARD_OPERATION_SUBSCRIBE,
		} {
			_, err := c.CallSyncboardTopic(context.Background(), op, "topic", nil)
			if refusal, ok := err.(*SyncboardError); !ok || refusal.Outcome != "not-sent" || refusal.Reason != "unavailable" || len(c.sbQueue) != 0 {
				t.Fatalf("%s alone did not refuse %v before dispatch: %v", only, op, err)
			}
		}
	}
}

func TestTopicDeliveryRequiresActiveBindingAndAcksAfterAdmission(t *testing.T) {
	c := topicClient()
	if !c.ActivateSyncboardTopic("e1", 1) {
		t.Fatal("activation failed")
	}
	value := bytes.Repeat([]byte("ü"), 6000)
	c.enqueueTopic(&pibridgepb.SyncboardNotification{
		Seq: 1, MessageId: "batch-1", Topic: "topic", CoordinatorEpoch: "e1",
		Value: value,
	}, 1)
	d := <-c.TopicDeliveries()
	if d.Duplicate || !c.TopicDeliveryAllowed(d) {
		t.Fatalf("delivery = %+v", d)
	}
	if !bytes.Equal(d.Value, value) {
		t.Fatal("topic value was truncated or mutated")
	}
	c.AckSyncboardTopic(d)
	if got := c.takeSyncboardAcks(); len(got) != 1 || got[0].GetCoordinatorEpoch() != "e1" ||
		got[0].GetSeq() != 1 || got[0].GetMessageId() != "batch-1" {
		t.Fatalf("ack = %+v", got)
	}
	if c.TopicDeliveryAllowed(d) {
		t.Fatal("acked delivery remained admissible")
	}
	c.enqueueTopic(&pibridgepb.SyncboardNotification{
		Seq: 1, MessageId: "batch-1", Topic: "topic", CoordinatorEpoch: "e1",
		Value: value,
	}, 1)
	dup := <-c.TopicDeliveries()
	if !dup.Duplicate {
		t.Fatalf("replay was not marked duplicate: %+v", dup)
	}
	c.AckSyncboardTopic(dup)
	if got := c.takeSyncboardAcks(); len(got) != 1 || got[0].GetSeq() != 1 {
		t.Fatalf("duplicate ack = %+v", got)
	}
}

func TestTopicRetirementDropsLateDeliveryAndNewEpochNeedsHigherBinding(t *testing.T) {
	c := topicClient()
	if !c.ActivateSyncboardTopic("e1", 4) {
		t.Fatal("activation failed")
	}
	c.retireTopic(&pibridgepb.SyncboardTopicRetired{
		RetiredEpoch: "e1", ThroughBindingSeq: 4,
	})
	c.enqueueTopic(&pibridgepb.SyncboardNotification{
		Seq: 9, MessageId: "late", Topic: "topic", CoordinatorEpoch: "e1",
		Value: []byte("late"),
	}, 1)
	select {
	case d := <-c.TopicDeliveries():
		t.Fatalf("late delivery was queued: %+v", d)
	default:
	}
	if c.ActivateSyncboardTopic("e2", 4) {
		t.Fatal("retired binding was reactivated")
	}
	if !c.ActivateSyncboardTopic("e3", 5) {
		t.Fatal("new binding above watermark was refused")
	}
}

func TestTopicEpochChangeResetsBatchHighWater(t *testing.T) {
	c := topicClient()
	if !c.ActivateSyncboardTopic("e1", 1) {
		t.Fatal("activation failed")
	}
	first := SyncboardTopicDelivery{Seq: 7, MessageID: "old", Topic: "topic", Epoch: "e1"}
	c.AckSyncboardTopic(first)
	if !c.ActivateSyncboardTopic("e2", 2) {
		t.Fatal("epoch change failed")
	}
	c.enqueueTopic(&pibridgepb.SyncboardNotification{
		Seq: 1, MessageId: "old", Topic: "topic", CoordinatorEpoch: "e2", Value: []byte("new"),
	}, 1)
	d := <-c.TopicDeliveries()
	if d.Duplicate || !c.TopicDeliveryAllowed(d) {
		t.Fatalf("first new-epoch batch was treated as late: %+v", d)
	}
}
