package clightning

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/wire"
	"github.com/elementsproject/glightning/glightning"
	"github.com/elementsproject/glightning/jrpc2"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
)

const knownOpeningID = "known"

type openingBackend struct {
	before, after []glightning.Transaction
	listErr       error
	sendErr       error
	result        glightning.TxResult
	sent          int
}

func (b *openingBackend) ListTransactions() ([]glightning.Transaction, error) {
	if b.sent > 0 {
		return b.after, b.listErr
	}
	return b.before, b.listErr
}

func (b *openingBackend) SendTx(string) (*glightning.TxResult, error) {
	b.sent++
	return &b.result, b.sendErr
}

func TestConfirmedTxDepth(t *testing.T) {
	if got, err := confirmedTxDepth(102, 100); err != nil || got != 3 {
		t.Fatalf("got %d confirmations, err=%v", got, err)
	}
	if got, err := confirmedTxDepth(99, 100); err != nil || got != 1 {
		t.Fatalf("got %d confirmations with a lagging tip, err=%v", got, err)
	}
	if maxCount := uint(math.MaxUint32); maxCount < ^uint(0) {
		if _, err := confirmedTxDepth(maxCount+1, 1); err == nil {
			t.Fatal("expected a confirmation count error")
		}
	}
}

type openingBroadcastCase struct {
	name         string
	backend      openingBackend
	wantID       string
	wantSent     int
	wantRejected bool
}

func (test *openingBroadcastCase) checkResult(t *testing.T, txID string, err error) {
	t.Helper()
	if got, want := txID, test.wantID; got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
	if (test.wantID == "") != (err != nil) {
		t.Fatalf("unexpected publication result: %v", err)
	}
	if got, want := test.backend.sent, test.wantSent; got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, want := errors.Is(err, swap.ErrOpeningTxRejected), test.wantRejected; got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func newOpeningFixture(t *testing.T) (*onchain.BitcoinOnChain, *swap.OpeningParams, glightning.TxResult) {
	t.Helper()
	key, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pubkey := hex.EncodeToString(key.PubKey().SerializeCompressed())
	params := &swap.OpeningParams{
		TakerPubkey: pubkey, MakerPubkey: pubkey, Amount: 100_000,
		ClaimPaymentHash: hex.EncodeToString(make([]byte, 32)),
	}
	chain := onchain.NewBitcoinOnChain(nil, 0, 0, &chaincfg.RegressionNetParams)
	script, err := chain.GetOutputScript(params)
	if err != nil {
		t.Fatal(err)
	}
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&wire.OutPoint{}, nil, nil))
	tx.AddTxOut(wire.NewTxOut(100_000, script))
	var raw bytes.Buffer
	if err := tx.Serialize(&raw); err != nil {
		t.Fatal(err)
	}

	return chain, params, glightning.TxResult{TxId: tx.TxHash().String(), SignedTx: hex.EncodeToString(raw.Bytes())}
}

func TestBroadcastOpeningTransaction(t *testing.T) {
	chain, params, sent := newOpeningFixture(t)
	txHex := sent.SignedTx
	changedID := glightning.TxResult{TxId: knownOpeningID, SignedTx: txHex}
	known := []glightning.Transaction{{Hash: "bad", RawTx: "zz"}, {Hash: knownOpeningID, RawTx: txHex}}
	rpcErr := &jrpc2.RpcError{Code: -1, Message: "not an unreleased txid"}
	t.Run("accepted before wallet listing catches up", func(t *testing.T) {
		client := &ClightningClient{bitcoinChain: chain}
		backend := &openingBackend{result: changedID}
		broadcast := func() (string, string, error) {
			return client.broadcastOpeningTransaction(backend, params, "prepared")
		}
		for range 2 {
			_, _, err := broadcast()
			if !errors.Is(err, errOpeningNotListed) {
				t.Fatalf("expected an unresolved opening, got %v", err)
			}
			// CLN forgets the prepared ID once txsend accepts it.
			backend.sendErr = rpcErr
		}
		backend.after = known
		id, signed, err := broadcast()
		if err != nil || id != knownOpeningID || signed != txHex {
			t.Fatalf("failed to recover the wallet transaction: id=%q err=%v", id, err)
		}
		if backend.sent != 1 {
			t.Fatalf("got %d sends, want one", backend.sent)
		}
	})

	for _, test := range []openingBroadcastCase{
		{name: "accepted", backend: openingBackend{result: sent}, wantID: sent.TxId, wantSent: 1},
		{name: "id changed by signing", backend: openingBackend{result: changedID, after: known}, wantID: knownOpeningID, wantSent: 1},
		{name: "id changed and not listed yet", backend: openingBackend{result: changedID}, wantSent: 1},
		{name: "sent earlier", backend: openingBackend{before: known}, wantID: knownOpeningID},
		{name: "rejected", backend: openingBackend{sendErr: rpcErr}, wantSent: 1, wantRejected: true},
		{name: "sent despite error", backend: openingBackend{sendErr: rpcErr, after: known}, wantID: knownOpeningID, wantSent: 1},
		{name: "timeout", backend: openingBackend{sendErr: errors.New("Request timed out")}, wantSent: 1},
		{name: "lookup failed", backend: openingBackend{listErr: rpcErr}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &ClightningClient{bitcoinChain: chain}
			txID, _, err := client.broadcastOpeningTransaction(&test.backend, params, "txid")
			test.checkResult(t, txID, err)
		})
	}
}
