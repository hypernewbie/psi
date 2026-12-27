package pibridge

import (
	"bytes"

	pibridgepb "psi/internal/pibridge/pb"
)

const maxRememberedTopicIDs = 1024

// SyncboardTopicDelivery is one complete immutable batch awaiting local
// host admission. Duplicate marks a replay that must be acked, not injected.
type SyncboardTopicDelivery struct {
	Seq        uint64
	MessageID  string
	Topic      string
	Epoch      string
	Value      []byte
	UpdatedAt  int64
	Generation uint64
	Duplicate  bool
}

// TopicDeliveries yields the bounded host-loop queue.
func (c *Client) TopicDeliveries() <-chan SyncboardTopicDelivery {
	if c == nil {
		return nil
	}
	return c.topicDeliveries
}

// ActivateSyncboardTopic records one validated subscribe result.
func (c *Client) ActivateSyncboardTopic(epoch string, binding uint64) bool {
	if c == nil || epoch == "" || binding == 0 {
		return false
	}
	c.topicMu.Lock()
	defer c.topicMu.Unlock()
	if binding <= c.topicRetired || binding < c.topicHighest {
		return false
	}
	if binding == c.topicHighest && epoch != c.topicEpoch {
		return false
	}
	if epoch != c.topicEpoch {
		c.topicLastSeq = 0
		c.topicSeen = make(map[string]struct{})
		c.topicSeenOrder = nil
	}
	c.topicEpoch = epoch
	c.topicHighest = binding
	return true
}

// TopicDeliveryAllowed rechecks the binding after the delivery left the
// reader. A late marker can retire a batch before the host loop admits it.
func (c *Client) TopicDeliveryAllowed(d SyncboardTopicDelivery) bool {
	if c == nil || d.Duplicate || d.MessageID == "" || d.Topic == "" || d.Epoch == "" {
		return false
	}
	c.topicMu.Lock()
	defer c.topicMu.Unlock()
	if d.Epoch != c.topicEpoch || c.topicHighest <= c.topicRetired {
		return false
	}
	if _, seen := c.topicSeen[d.MessageID]; seen {
		return false
	}
	return d.Seq > c.topicLastSeq
}

// AckSyncboardTopic confirms one notification after checked host admission.
// Duplicate replays are acked without advancing the high-water.
func (c *Client) AckSyncboardTopic(d SyncboardTopicDelivery) {
	if c == nil || d.MessageID == "" || d.Epoch == "" {
		return
	}
	c.topicMu.Lock()
	if !d.Duplicate {
		if _, seen := c.topicSeen[d.MessageID]; !seen {
			c.topicSeen[d.MessageID] = struct{}{}
			c.topicSeenOrder = append(c.topicSeenOrder, d.MessageID)
			if len(c.topicSeenOrder) > maxRememberedTopicIDs {
				oldest := c.topicSeenOrder[0]
				c.topicSeenOrder = c.topicSeenOrder[1:]
				delete(c.topicSeen, oldest)
			}
		}
		if d.Seq > c.topicLastSeq {
			c.topicLastSeq = d.Seq
		}
	}
	c.sbAcks = append(c.sbAcks, &pibridgepb.SyncboardPushAck{
		Seq: d.Seq, MessageId: d.MessageID, CoordinatorEpoch: d.Epoch,
	})
	c.topicMu.Unlock()
	c.poke()
}

func (c *Client) enqueueTopic(note *pibridgepb.SyncboardNotification, gen uint64) {
	if c == nil || note == nil || note.GetMessageId() == "" || note.GetCoordinatorEpoch() == "" {
		return
	}
	d := SyncboardTopicDelivery{
		Seq: note.GetSeq(), MessageID: note.GetMessageId(), Topic: note.GetTopic(),
		Epoch: note.GetCoordinatorEpoch(), Value: bytes.Clone(note.GetValue()),
		UpdatedAt: note.GetUpdatedAtUnixMs(), Generation: gen,
	}
	c.topicMu.Lock()
	if _, seen := c.topicSeen[d.MessageID]; seen {
		d.Duplicate = true
	} else if d.Epoch != c.topicEpoch || c.topicHighest <= c.topicRetired {
		c.topicMu.Unlock()
		return
	} else if d.Seq <= c.topicLastSeq {
		d.Duplicate = true
	}
	c.topicMu.Unlock()
	select {
	case c.topicDeliveries <- d:
	default:
		// No ack: Phi keeps the batch retained for a later retry.
	}
}

func (c *Client) retireTopic(marker *pibridgepb.SyncboardTopicRetired) {
	if c == nil || marker == nil {
		return
	}
	c.topicMu.Lock()
	if marker.GetThroughBindingSeq() > c.topicRetired {
		c.topicRetired = marker.GetThroughBindingSeq()
	}
	if c.topicHighest <= c.topicRetired {
		c.topicEpoch = ""
	}
	c.topicMu.Unlock()
}

func (c *Client) takeSyncboardAcks() []*pibridgepb.SyncboardPushAck {
	c.sbMu.Lock()
	defer c.sbMu.Unlock()
	acks := c.sbAcks
	c.sbAcks = nil
	return acks
}

func (c *Client) syncboardAckMessage(ack *pibridgepb.SyncboardPushAck, gen uint64) *pibridgepb.PiToPhi {
	return &pibridgepb.PiToPhi{
		PaneId: c.paneID, ProcessId: c.processID, RuntimeGeneration: gen,
		Payload: &pibridgepb.PiToPhi_SyncboardPushAck{SyncboardPushAck: ack},
	}
}
