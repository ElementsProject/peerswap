package clightning_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/wire"
	"github.com/elementsproject/glightning/gbitcoin"
	"github.com/elementsproject/peerswap/clightning"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
	"github.com/elementsproject/peerswap/testframework"
)

type fixedEstimator struct{ satPerKw btcutil.Amount }

func (e fixedEstimator) EstimateFeePerKW(uint32) (btcutil.Amount, error) { return e.satPerKw, nil }
func (fixedEstimator) Start() error                                      { return nil }

type testKeySigner struct{ key *btcec.PrivateKey }

func (s testKeySigner) Sign(hash []byte) (*ecdsa.Signature, error) {
	return ecdsa.Sign(s.key, hash), nil
}

// The mempool must not see a transaction until the explicit publish call.
func TestOpeningAndClaimRecoveryOnCln(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run this test")
	}
	t.Parallel()

	// The path of the RPC socket is limited to about 100 characters.
	dir, err := os.MkdirTemp("", "cln")
	checkTxStep(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bitcoind, err := testframework.NewBitcoinNode(dir, 1)
	checkTxStep(t, err)
	checkTxStep(t, bitcoind.Run(true))
	t.Cleanup(bitcoind.Kill)
	lightningd, err := testframework.NewCLightningNode(dir, bitcoind, 1)
	checkTxStep(t, err)
	// The default port of the plugin may be in use.
	lightningd.AppendCmdLine([]string{"--disable-plugin=cln-grpc"})
	checkTxStep(t, lightningd.Run(true, true))
	t.Cleanup(lightningd.Kill)
	info, err := lightningd.Rpc.GetInfo()
	checkTxStep(t, err)

	gbitcoinClient := gbitcoin.NewBitcoin(bitcoind.RpcUser, bitcoind.RpcPassword, "")
	checkTxStep(t, gbitcoinClient.StartUp("http://127.0.0.1", "", testRPCPort(t, bitcoind.RpcPort)))
	client := clightning.NewWalletForTest(info.Version, lightningd.Rpc, gbitcoinClient,
		onchain.NewBitcoinOnChain(fixedEstimator{250}, 250, 250, &chaincfg.RegressionNetParams))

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
		balance, err := client.GetOnchainBalance()
		return err == nil && balance > 0
	}, time.Minute))

	taker, err := btcec.NewPrivateKey()
	checkTxStep(t, err)
	maker, err := btcec.NewPrivateKey()
	checkTxStep(t, err)
	newParams := func(preimage []byte) *swap.OpeningParams {
		hash := sha256.Sum256(preimage)
		return &swap.OpeningParams{
			TakerPubkey:      hex.EncodeToString(taker.PubKey().SerializeCompressed()),
			MakerPubkey:      hex.EncodeToString(maker.PubKey().SerializeCompressed()),
			ClaimPaymentHash: hex.EncodeToString(hash[:]),
			Amount:           100_000,
			CSV:              onchain.BitcoinCsv,
		}
	}

	// A prepared transaction that is gone, e.g. after a restart, is certainly
	// not broadcast. Discarding it releases the coins.
	lost := newParams([]byte("lost"))
	lostHex, _, lostID, _, _, err := client.CreateOpeningTransaction(lost)
	checkTxStep(t, err)
	_, err = lightningd.Rpc.DiscardTx(lostID)
	checkTxStep(t, err)
	_, _, err = client.BroadcastOpeningTransaction(lost, lostID, lostHex, 0)
	if !errors.Is(err, swap.ErrOpeningTxRejected) {
		t.Fatalf("got %v, want %v", err, swap.ErrOpeningTxRejected)
	}

	// Creating the transaction must not broadcast it, broadcasting it can be
	// repeated.
	preimage := make([]byte, 32)
	params := newParams(preimage)
	preparedHex, _, preparedID, _, _, err := client.CreateOpeningTransaction(params)
	checkTxStep(t, err)
	checkMempool()
	var openingID, openingHex string
	for range 2 {
		openingID, openingHex, err = client.BroadcastOpeningTransaction(params, preparedID, preparedHex, 0)
		checkTxStep(t, err)
		checkMempool(openingID)
		// The claims derive the outpoint from the hex.
		if got, want := decodeTestTx(t, openingHex).TxHash().String(), openingID; got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	checkTxStep(t, bitcoind.GenerateBlocks(1))
	checkTxStep(t, testframework.WaitFor(func() bool {
		confirmations, err := client.GetTxConfirmations(openingID, 0)
		return err == nil && confirmations == 1
	}, time.Minute))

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
	confirmations, err := client.GetTxConfirmations(claimID, 0)
	checkTxStep(t, err)
	if confirmations != 0 {
		t.Fatalf("expected zero, got %v", confirmations)
	}

	checkTxStep(t, bitcoind.GenerateBlocks(3))
	checkTxStep(t, testframework.WaitFor(func() bool {
		confirmations, err := client.GetTxConfirmations(claimID, 0)
		return err == nil && confirmations == 3
	}, time.Minute))
}

func testRPCPort(t *testing.T, port int) uint {
	t.Helper()
	if port <= 0 || port > 65535 {
		t.Fatalf("invalid bitcoind RPC port %d", port)
	}
	return uint(port)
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
