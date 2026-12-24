package lwk

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"github.com/checksum0/go-electrum/electrum"
	mock "github.com/elementsproject/peerswap/electrum/mock"
	"github.com/elementsproject/peerswap/swap"
	"github.com/vulpemventures/go-elements/transaction"
	"go.uber.org/mock/gomock"
)

const testClaimID = "claim"

func TestLWKClaimConfirmations(t *testing.T) {
	script := append([]byte{0x00, 0x20}, make([]byte, 32)...)
	// Explicit asset and value.
	asset := append([]byte{0x01}, make([]byte, 32)...)
	value := append([]byte{0x01}, make([]byte, 8)...)
	opening := transaction.NewTx(2)
	opening.AddOutput(transaction.NewTxOutput(asset, value, []byte{0x51}))
	opening.AddOutput(transaction.NewTxOutput(asset, value, script))
	openingHex, err := opening.ToHex()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(script)
	slices.Reverse(hash[:])
	scripthash := hex.EncodeToString(hash[:])

	claim := &swap.ClaimTx{TxID: testClaimID, OpeningTxHex: openingHex, OpeningVout: 1, Height: 110}
	for _, tc := range []struct {
		name    string
		history []*electrum.GetMempoolResult
		want    uint32
	}{
		{"unknown", []*electrum.GetMempoolResult{{Hash: "opening", Height: 100}}, 0},
		{"in mempool", []*electrum.GetMempoolResult{{Hash: testClaimID, Height: 0}}, 0},
		{"confirmed", []*electrum.GetMempoolResult{{Hash: "opening", Height: 100}, {Hash: testClaimID, Height: 109}}, 2},
		{"unconfirmed", []*electrum.GetMempoolResult{{Hash: testClaimID, Height: -1}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := mock.NewMockRPC(gomock.NewController(t))
			rpc.EXPECT().GetHistory(gomock.Any(), scripthash).Return(tc.history, nil)
			w := &LWKRpcWallet{electrumClient: rpc}
			got, err := w.GetClaimConfirmations(claim)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := got, tc.want; got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}

	rpc := mock.NewMockRPC(gomock.NewController(t))
	rpc.EXPECT().
		GetHistory(gomock.Any(), scripthash).
		Return([]*electrum.GetMempoolResult{{Hash: testClaimID, Height: 111}}, nil)
	_, err = (&LWKRpcWallet{electrumClient: rpc}).GetClaimConfirmations(claim)
	if err == nil {
		t.Fatal("expected an error for a confirmation beyond the tip")
	}

	rpc.EXPECT().GetRawTransaction(gomock.Any(), "lost").Return("", errors.New("permanent error: missing transaction"))
	txHex, err := (&LWKRpcWallet{electrumClient: rpc}).GetRawTransaction("lost")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(txHex); got != 0 {
		t.Fatalf("len(txHex) = %d, want %d", got, 0)
	}
}
