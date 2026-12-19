package ourchat

import (
	"testing"
	"time"
)

func TestDropStaleInboundUnblocksConversation(t *testing.T) {
	now := time.Now()
	st := &channelState{
		path: "",
		data: stateData{
			Version: stateVersion,
			Inbound: map[string]map[string]*inboundEntry{
				"c_old": {
					"m_old": {Status: "failed", Attempts: 2, LastAttempt: now.Add(-72 * time.Hour).Unix()},
				},
				"c_new": {
					"m_new": {Status: "failed", Attempts: 1, LastAttempt: now.Add(-time.Minute).Unix()},
				},
			},
			LastSeen: map[string][]string{},
		},
	}
	if n := st.DropStaleInbound(now, staleInboundMaxAge); n != 1 {
		t.Fatalf("dropped = %d, want 1", n)
	}
	if st.PendingInboundForConv("c_old") {
		t.Fatal("stale entry still pins c_old")
	}
	if !st.Seen("c_old", "m_old") {
		t.Fatal("stale message was not marked seen")
	}
	if !st.PendingInboundForConv("c_new") {
		t.Fatal("fresh retryable entry was dropped")
	}
}
