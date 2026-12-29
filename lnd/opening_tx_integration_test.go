package lnd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/wire"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
	"github.com/elementsproject/peerswap/test"
	"github.com/elementsproject/peerswap/testframework"
	"github.com/lightningnetwork/lnd/lnrpc"
)

type fixedEstimator struct{ satPerKw btcutil.Amount }

func (e fixedEstimator) EstimateFeePerKW(uint32) (btcutil.Amount, error) { return e.satPerKw, nil }
func (fixedEstimator) Start() error                                      { return nil }

type testKeySigner struct{ key *btcec.PrivateKey }

func (s testKeySigner) Sign(hash []byte) (*ecdsa.Signature, error) {
	return ecdsa.Sign(s.key, hash), nil
}

// The mempool must not see a transaction until the explicit publish call.
func TestOpeningAndClaimRecoveryOnLnd(t *testing.T) {
	test.IsIntegrationTest(t)
	t.Parallel()

	bitcoind, _, cc, err := txwatcherNodeSetup(t, t.TempDir())
	checkTxStep(t, err)
	ctx := context.Background()
	chain := onchain.NewBitcoinOnChain(fixedEstimator{250}, 250, 250, &chaincfg.RegressionNetParams)
	client, err := NewClient(ctx, cc, nil, nil, chain)
	checkTxStep(t, err)

	checkMempool := func(want ...string) {
		t.Helper()
		res, err := bitcoind.Call("getrawmempool")
		checkTxStep(t, err)
		var txs []string
		checkTxStep(t, res.GetObject(&txs))
		if !slices.Equal(txs, want) {
			t.Fatalf("mempool = %v, want %v", txs, want)
		}
	}
	address, err := client.NewAddress()
	checkTxStep(t, err)
	_, err = bitcoind.Call("sendtoaddress", address, 1)
	checkTxStep(t, err)
	checkTxStep(t, bitcoind.GenerateBlocks(6))
	checkTxStep(t, testframework.WaitFor(func() bool {
		balance, err := client.lndClient.WalletBalance(ctx, &lnrpc.WalletBalanceRequest{})
		return err == nil && balance.ConfirmedBalance > 0
	}, time.Minute))

	// Creating the transaction must not broadcast it.
	taker, err := btcec.NewPrivateKey()
	checkTxStep(t, err)
	maker, err := btcec.NewPrivateKey()
	checkTxStep(t, err)
	preimage := make([]byte, 32)
	hash := sha256.Sum256(preimage)
	params := &swap.OpeningParams{
		TakerPubkey:      hex.EncodeToString(taker.PubKey().SerializeCompressed()),
		MakerPubkey:      hex.EncodeToString(maker.PubKey().SerializeCompressed()),
		ClaimPaymentHash: hex.EncodeToString(hash[:]),
		Amount:           100_000,
		CSV:              onchain.BitcoinCsv,
	}
	openingHex, _, openingID, _, _, err := client.CreateOpeningTransaction(params)
	checkTxStep(t, err)
	checkMempool()
	info, err := client.lndClient.GetInfo(ctx, &lnrpc.GetInfoRequest{})
	checkTxStep(t, err)
	height := info.BlockHeight

	// Without its signature the transaction is certainly not broadcast.
	tx := decodeTestTx(t, openingHex)
	for _, in := range tx.TxIn {
		in.Witness = nil
	}
	var unsigned bytes.Buffer
	checkTxStep(t, tx.Serialize(&unsigned))
	_, _, err = client.BroadcastOpeningTransaction(params, openingID, hex.EncodeToString(unsigned.Bytes()), height)
	if !errors.Is(err, swap.ErrOpeningTxRejected) {
		t.Fatalf("got %v, want %v", err, swap.ErrOpeningTxRejected)
	}

	// Broadcasting can be repeated, in the mempool and once confirmed.
	for range 2 {
		_, _, err = client.BroadcastOpeningTransaction(params, openingID, openingHex, height)
		checkTxStep(t, err)
		checkMempool(openingID)
	}
	checkTxStep(t, bitcoind.GenerateBlocks(1))
	checkTxStep(t, testframework.WaitFor(func() bool {
		confirmations, err := client.GetTxConfirmations(openingID, height)
		return err == nil && confirmations == 1
	}, time.Minute))
	_, _, err = client.BroadcastOpeningTransaction(params, openingID, openingHex, height)
	checkTxStep(t, err)

	// Replaying the saved bytes after a restart must preserve the outpoint.
	claimParams := &swap.ClaimParams{
		Preimage: hex.EncodeToString(preimage), Signer: testKeySigner{taker}, OpeningTxHex: openingHex,
	}
	claimID, claimHex, _, err := client.CreatePreimageSpendingTransaction(params, claimParams)
	checkTxStep(t, err)
	checkMempool()
	checkTxStep(t, client.PublishRawTransaction(claimHex))
	checkMempool(claimID)
	checkTxStep(t, client.PublishRawTransaction(claimHex))
	confirmations, err := client.GetTxConfirmations(claimID, height)
	checkTxStep(t, err)
	if confirmations != 0 {
		t.Fatalf("expected zero, got %v", confirmations)
	}

	checkTxStep(t, bitcoind.GenerateBlocks(3))
	checkTxStep(t, testframework.WaitFor(func() bool {
		confirmations, err := client.GetTxConfirmations(claimID, height)
		return err == nil && confirmations == 3
	}, time.Minute))
}

func decodeTestTx(t *testing.T, txHex string) *wire.MsgTx {
	t.Helper()
	raw, err := hex.DecodeString(txHex)
	checkTxStep(t, err)
	tx := wire.NewMsgTx(wire.TxVersion)
	checkTxStep(t, tx.Deserialize(bytes.NewReader(raw)))
	return tx
}

func checkTxStep(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
