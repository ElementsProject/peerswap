// Package wallet tests confirmation tracking for Elements RPC wallets.
package wallet

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/elementsproject/glightning/gelements"
	"github.com/elementsproject/glightning/jrpc2"
	"github.com/elementsproject/peerswap/swap"
)

const (
	testOpeningID = "opening"
	testClaimID   = "claim"
)

// txOutClient answers gettxout and getrawtransaction from maps.
type txOutClient struct {
	RpcClient
	outs      map[string]*gelements.TxOutResp
	txs       map[string]string
	blocks    map[string]string
	heights   []uint32
	hashErr   error
	lookupErr error
}

func (c *txOutClient) GetTxOut(txid string, vout uint32) (*gelements.TxOutResp, error) {
	return c.outs[fmt.Sprintf("%s:%d", txid, vout)], nil
}

func (c *txOutClient) GetBlockHash(height uint32) (string, error) {
	c.heights = append(c.heights, height)
	return fmt.Sprintf("block-%d", height), c.hashErr
}

func (c *txOutClient) GetRawtransactionWithBlockHash(txid, hash string) (string, error) {
	if c.lookupErr != nil {
		return "", c.lookupErr
	}
	if c.blocks[hash] == txid {
		return "00", nil
	}
	return "", &jrpc2.RpcError{Code: -5, Message: "No such transaction in this block"}
}

func (c *txOutClient) GetRawtransaction(txid string) (string, error) {
	if tx, ok := c.txs[txid]; ok {
		return tx, nil
	}
	return "", &jrpc2.RpcError{Code: -5, Message: "No such mempool or blockchain transaction"}
}

func TestElementsClaimConfirmations(t *testing.T) {
	claim := &swap.ClaimTx{
		TxID:           testClaimID,
		OpeningTxID:    testOpeningID,
		OpeningVout:    1,
		StartingHeight: 98,
		Height:         100,
	}
	for _, tc := range []struct {
		name string
		outs map[string]*gelements.TxOutResp
		want uint32
	}{
		{"in mempool", map[string]*gelements.TxOutResp{"claim:0": {BestBlockHash: "block-100", Confirmations: 0}}, 0},
		{"confirmed", map[string]*gelements.TxOutResp{"claim:0": {Confirmations: 3}}, 3},
		{"dropped", map[string]*gelements.TxOutResp{"opening:1": {Confirmations: 10}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &txOutClient{outs: tc.outs}
			w := &ElementsRpcWallet{rpcClient: client}
			got, err := w.GetClaimConfirmations(claim)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := got, tc.want; got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
			if got := len(client.heights); got != 0 {
				t.Fatalf("len(client.heights) = %d, want %d", got, 0)
			}
		})
	}
}

func TestElementsSpentClaimOutput(t *testing.T) {
	claim := &swap.ClaimTx{
		TxID:           testClaimID,
		OpeningTxID:    testOpeningID,
		OpeningVout:    1,
		StartingHeight: 98,
		Height:         100,
	}
	for _, tc := range []struct {
		name    string
		blocks  map[string]string
		want    uint32
		heights []uint32
	}{
		{"claim spent in same block", map[string]string{"block-100": testClaimID}, 1, []uint32{100}},
		{"claim spent later", map[string]string{"block-98": testClaimID}, 3, []uint32{100, 99, 98}},
		{"another spend", map[string]string{"block-99": "other"}, 0, []uint32{100, 99, 98}},
		{"unknown claim", nil, 0, []uint32{100, 99, 98}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &txOutClient{blocks: tc.blocks}
			w := &ElementsRpcWallet{rpcClient: client}
			got, err := w.GetClaimConfirmations(claim)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := got, tc.want; got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
			if got, want := client.heights, tc.heights; !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestElementsClaimLookupFailure(t *testing.T) {
	rpcErr := errors.New("node offline")
	claim := &swap.ClaimTx{TxID: testClaimID, OpeningTxID: testOpeningID, Height: 100}
	for _, client := range []*txOutClient{{hashErr: rpcErr}, {lookupErr: rpcErr}} {
		w := &ElementsRpcWallet{rpcClient: client}
		got, err := w.GetClaimConfirmations(claim)
		if !errors.Is(err, rpcErr) {
			t.Fatalf("got %v, want %v", err, rpcErr)
		}
		if got != 0 {
			t.Fatalf("expected zero, got %v", got)
		}
	}
}

func TestElementsClaimLookupBound(t *testing.T) {
	client := &txOutClient{}
	w := &ElementsRpcWallet{rpcClient: client}
	claim := &swap.ClaimTx{TxID: testClaimID, OpeningTxID: testOpeningID, Height: 2_000_000}
	got, err := w.GetClaimConfirmations(claim)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("expected zero, got %v", got)
	}
	if got := len(client.heights); got != claimScanBlocks {
		t.Fatalf("len(client.heights) = %d, want %d", got, claimScanBlocks)
	}
}

func TestElementsGetRawTransaction(t *testing.T) {
	w := &ElementsRpcWallet{rpcClient: &txOutClient{txs: map[string]string{"known": "00"}}}
	txHex, err := w.GetRawTransaction("known")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := txHex, "00"; got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
	txHex, err = w.GetRawTransaction("unknown")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(txHex); got != 0 {
		t.Fatalf("len(txHex) = %d, want %d", got, 0)
	}
}
