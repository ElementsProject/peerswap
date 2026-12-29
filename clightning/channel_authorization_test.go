package clightning

import "testing"

func TestHasActiveChannel(t *testing.T) {
	const normal = "CHANNELD_NORMAL"
	client := &ClightningClient{}
	channels := []PeerChannel{
		{PeerId: "alice", ShortChannelId: "100x2x3", PeerConnected: true, State: normal},
		{PeerId: "bob", ShortChannelId: "101x2x3", PeerConnected: true, State: normal},
		{PeerId: "bob", ShortChannelId: "102x2x3", PeerConnected: false, State: normal},
	}
	for scid, want := range map[string]bool{
		"101x2x3": true,
		"101:2:3": true,
		"100x2x3": false,
		"102x2x3": false,
		"103x2x3": false,
	} {
		if got := client.hasActiveChannel(channels, "bob", scid); got != want {
			t.Errorf("channel %s: got %v, want %v", scid, got, want)
		}
	}
}
