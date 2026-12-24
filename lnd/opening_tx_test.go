package lnd

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/elementsproject/peerswap/swap"
	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/lightningnetwork/lnd/lnrpc/walletrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type broadcastWallet struct {
	walletrpc.WalletKitClient
	publishError string
	err          error
}

func (w *broadcastWallet) PublishTransaction(
	context.Context,
	*walletrpc.Transaction,
	...grpc.CallOption,
) (*walletrpc.PublishResponse, error) {
	if w.err != nil {
		return nil, w.err
	}
	return &walletrpc.PublishResponse{PublishError: w.publishError}, nil
}

type broadcastLightning struct {
	lnrpc.LightningClient
	txs []*lnrpc.Transaction
	err error
}

func (l *broadcastLightning) GetTransactions(
	_ context.Context,
	req *lnrpc.GetTransactionsRequest,
	_ ...grpc.CallOption,
) (*lnrpc.TransactionDetails, error) {
	if req.EndHeight != -1 || req.StartHeight != 100 {
		return nil, errors.New("unexpected range")
	}
	return &lnrpc.TransactionDetails{Transactions: l.txs}, l.err
}

func TestClaimLookupHeight(t *testing.T) {
	lightning := &broadcastLightning{txs: []*lnrpc.Transaction{{TxHash: "txid", NumConfirmations: 3}}}
	client := &Client{ctx: context.Background(), lndClient: lightning}
	if got, err := client.GetTxConfirmations("txid", 100); err != nil || got != 3 {
		t.Fatalf("got %d confirmations, err=%v", got, err)
	}
	// An unrepresentable height must fail before an RPC is attempted.
	client.lndClient = nil
	if _, err := client.GetTxConfirmations("txid", math.MaxInt32+1); err == nil {
		t.Fatal("expected a starting height error")
	}
}

func TestBroadcastOpeningTransaction(t *testing.T) {
	rejected := status.Error(codes.Unknown, "min relay fee not met")
	tx := func(confirmations int32) []*lnrpc.Transaction {
		return []*lnrpc.Transaction{
			{TxHash: "other", NumConfirmations: 9},
			{TxHash: "txid", NumConfirmations: confirmations},
		}
	}
	for _, test := range []struct {
		name         string
		wallet       broadcastWallet
		lightning    broadcastLightning
		wantErr      bool
		wantRejected bool
	}{
		{name: "accepted"},
		{name: "rejected", wallet: broadcastWallet{err: rejected}, wantErr: true, wantRejected: true},
		{name: "rejected in response", wallet: broadcastWallet{publishError: "bad"}, wantErr: true, wantRejected: true},
		{name: "confirmed earlier", wallet: broadcastWallet{err: rejected}, lightning: broadcastLightning{txs: tx(1)}},
		{name: "still in wallet", wallet: broadcastWallet{err: rejected}, lightning: broadcastLightning{txs: tx(0)}, wantErr: true},
		{name: "connection lost", wallet: broadcastWallet{err: status.Error(codes.Unavailable, "eof")}, wantErr: true},
		{name: "timeout", wallet: broadcastWallet{err: status.Error(codes.DeadlineExceeded, "")}, wantErr: true},
		{name: "lookup failed", wallet: broadcastWallet{err: rejected}, lightning: broadcastLightning{err: errors.New("down")}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &Client{ctx: context.Background(), walletClient: &test.wallet, lndClient: &test.lightning}
			txID, txHex, err := client.BroadcastOpeningTransaction(nil, "txid", "00", 100)
			if (test.wantErr) != (err != nil) {
				t.Fatalf("unexpected publication result: %v", err)
			}
			if got, want := errors.Is(err, swap.ErrOpeningTxRejected), test.wantRejected; got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
			if !test.wantErr {
				if txID != "txid" || txHex != "00" {
					t.Fatalf("unexpected transaction %s, %s", txID, txHex)
				}
			}
		})
	}
}
