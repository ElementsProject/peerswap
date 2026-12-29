package lnd

import (
	"context"
	"testing"

	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/lightningnetwork/lnd/lnwire"
	"google.golang.org/grpc"
)

type channelListClient struct {
	lnrpc.LightningClient
	channels []*lnrpc.Channel
}

func (l channelListClient) ListChannels(
	context.Context, *lnrpc.ListChannelsRequest, ...grpc.CallOption,
) (*lnrpc.ListChannelsResponse, error) {
	return &lnrpc.ListChannelsResponse{Channels: l.channels}, nil
}

func TestHasChannel(t *testing.T) {
	id := func(height uint32) uint64 {
		channel := lnwire.ShortChannelID{BlockHeight: height, TxIndex: 2, TxPosition: 3}
		return channel.ToUint64()
	}
	rpc := channelListClient{channels: []*lnrpc.Channel{
		{RemotePubkey: "aa", ChanId: id(100), Active: true},
		{RemotePubkey: "bb", ChanId: id(101), Active: true},
		{RemotePubkey: "bb", ChanId: id(102), Active: false},
	}}
	client := &Client{ctx: context.Background(), lndClient: rpc}
	for scid, want := range map[string]bool{
		"101x2x3": true,
		"101:2:3": true,
		"100x2x3": false,
		"102x2x3": false,
		"103x2x3": false,
	} {
		if got, err := client.HasChannel("bb", scid); err != nil || got != want {
			t.Errorf("channel %s: got %v, %v, want %v", scid, got, err, want)
		}
	}
}
