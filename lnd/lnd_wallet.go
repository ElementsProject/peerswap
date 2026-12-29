package lnd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	"github.com/btcsuite/btcd/btcutil/psbt"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/elementsproject/peerswap/lightning"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
	"github.com/lightningnetwork/lnd/lnrpc"
	"github.com/lightningnetwork/lnd/lnrpc/walletrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ swap.ClaimTracker = (*Client)(nil)

func (l *Client) CreateOpeningTransaction(swapParams *swap.OpeningParams) (rawTxHex, address, txId string, fee uint64, vout uint32, err error) {
	addr, err := l.bitcoinOnChain.CreateOpeningAddress(swapParams, onchain.BitcoinCsv)
	if err != nil {
		return "", "", "", 0, 0, err
	}

	fundPsbtTemplate := &walletrpc.TxTemplate{
		Outputs: map[string]uint64{
			addr: swapParams.Amount,
		},
	}
	fundRes, err := l.walletClient.FundPsbt(l.ctx, &walletrpc.FundPsbtRequest{
		Template: &walletrpc.FundPsbtRequest_Raw{Raw: fundPsbtTemplate},
		Fees:     &walletrpc.FundPsbtRequest_TargetConf{TargetConf: 3},
	})
	if err != nil {
		return "", "", "", 0, 0, err
	}
	unsignedPacket, err := psbt.NewFromRawBytes(bytes.NewReader(fundRes.FundedPsbt), false)
	if err != nil {
		return "", "", "", 0, 0, err
	}

	bytesBuffer := new(bytes.Buffer)
	err = unsignedPacket.Serialize(bytesBuffer)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	finalizeRes, err := l.walletClient.FinalizePsbt(l.ctx, &walletrpc.FinalizePsbtRequest{
		FundedPsbt: bytesBuffer.Bytes(),
	})
	if err != nil {
		return "", "", "", 0, 0, err
	}
	psbtString := base64.StdEncoding.EncodeToString(finalizeRes.SignedPsbt)
	rawTxHex = hex.EncodeToString(finalizeRes.RawFinalTx)

	fee, err = l.bitcoinOnChain.GetFeeSatsFromTx(psbtString, rawTxHex)
	if err != nil {
		return "", "", "", 0, 0, err
	}

	ok, vout, err := l.bitcoinOnChain.GetVoutAndVerify(rawTxHex, swapParams)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	if !ok {
		return "", "", "", 0, 0, errors.New("opening transaction does not have the expected output")
	}
	txBytes, err := hex.DecodeString(rawTxHex)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	openingTx := wire.NewMsgTx(2)
	err = openingTx.Deserialize(bytes.NewReader(txBytes))
	if err != nil {
		return "", "", "", 0, 0, err
	}

	return rawTxHex, addr, openingTx.TxHash().String(), fee, vout, nil
}

// BroadcastOpeningTransaction broadcasts the signed opening transaction. LND
// treats a transaction that is already in the mempool or confirmed as success.
func (l *Client) BroadcastOpeningTransaction(
	_ *swap.OpeningParams,
	txID, txHex string,
	startingHeight uint32,
) (finalTxID, finalTxHex string, err error) {
	publishErr := l.PublishRawTransaction(txHex)
	if publishErr == nil {
		return txID, txHex, nil
	}
	switch status.Code(publishErr) {
	case codes.Unavailable, codes.Canceled, codes.DeadlineExceeded:
		// LND may have processed the request.
		return "", "", publishErr
	}

	known, err := l.findTransaction(txID, startingHeight)
	if err != nil {
		return "", "", fmt.Errorf("could not look up opening transaction after %w: %w", publishErr, err)
	}
	switch {
	case known == nil:
		return "", "", fmt.Errorf("%w: %w", swap.ErrOpeningTxRejected, publishErr)
	case known.NumConfirmations > 0:
		return txID, txHex, nil
	default:
		// LND still has the transaction and will broadcast it again itself.
		return "", "", fmt.Errorf("opening transaction is not accepted yet: %w", publishErr)
	}
}

// PublishRawTransaction broadcasts a signed transaction.
func (l *Client) PublishRawTransaction(txHex string) error {
	txBytes, err := hex.DecodeString(txHex)
	if err != nil {
		return err
	}
	res, err := l.walletClient.PublishTransaction(l.ctx, &walletrpc.Transaction{TxHex: txBytes})
	if err != nil {
		return err
	}
	if res.PublishError != "" {
		return errors.New(res.PublishError)
	}
	return nil
}

// GetTxConfirmations returns the confirmations of a wallet transaction, or 0 if
// it is unconfirmed or unknown.
func (l *Client) GetTxConfirmations(txID string, startingHeight uint32) (uint32, error) {
	tx, err := l.findTransaction(txID, startingHeight)
	if err != nil || tx == nil || tx.NumConfirmations < 0 {
		return 0, err
	}
	return uint32(tx.NumConfirmations), nil
}

// GetClaimConfirmations returns the confirmations of a claim, or 0 if it is
// unconfirmed or unknown.
func (l *Client) GetClaimConfirmations(claim *swap.ClaimTx) (uint32, error) {
	return l.GetTxConfirmations(claim.TxID, claim.StartingHeight)
}

// GetClaimTxHex returns a claim that the wallet knows, or "".
func (l *Client) GetClaimTxHex(claim *swap.ClaimTx) (string, error) {
	tx, err := l.findTransaction(claim.TxID, claim.StartingHeight)
	if err != nil || tx == nil {
		return "", err
	}
	return tx.RawTxHex, nil
}

// findTransaction returns the wallet transaction with the given id, or nil if
// the wallet does not know it.
func (l *Client) findTransaction(txID string, startingHeight uint32) (*lnrpc.Transaction, error) {
	if startingHeight > math.MaxInt32 {
		return nil, fmt.Errorf("starting height %d exceeds LND's maximum block height", startingHeight)
	}
	res, err := l.lndClient.GetTransactions(l.ctx, &lnrpc.GetTransactionsRequest{
		StartHeight: int32(startingHeight),
		EndHeight:   -1, // Include unconfirmed transactions.
	})
	if err != nil {
		return nil, err
	}
	for _, tx := range res.Transactions {
		if tx.TxHash == txID {
			return tx, nil
		}
	}
	return nil, nil
}

func (l *Client) CreatePreimageSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams) (string, string, string, error) {
	_, vout, err := l.bitcoinOnChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}

	newAddr, err := l.NewAddress()
	if err != nil {
		return "", "", "", err
	}

	tx, sigHash, redeemScript, err := l.bitcoinOnChain.PrepareSpendingTransaction(swapParams, claimParams, newAddr, vout, 0, 0)
	if err != nil {
		return "", "", "", err
	}
	sigBytes, err := claimParams.Signer.Sign(sigHash)
	if err != nil {
		return "", "", "", err
	}

	preimage, err := lightning.MakePreimageFromStr(claimParams.Preimage)
	if err != nil {
		return "", "", "", err
	}

	tx.TxIn[0].Witness = onchain.GetPreimageWitness(sigBytes.Serialize(), preimage[:], redeemScript)

	bytesBuffer := new(bytes.Buffer)

	err = tx.Serialize(bytesBuffer)
	if err != nil {
		return "", "", "", err
	}

	txHex := hex.EncodeToString(bytesBuffer.Bytes())

	return tx.TxHash().String(), txHex, newAddr, nil
}

func (l *Client) CreateCsvSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams) (string, string, string, error) {
	newAddr, err := l.NewAddress()
	if err != nil {
		return "", "", "", err
	}
	_, vout, err := l.bitcoinOnChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}
	tx, sigHash, redeemScript, err := l.bitcoinOnChain.PrepareSpendingTransaction(swapParams, claimParams, newAddr, vout, onchain.BitcoinCsv, 0)
	if err != nil {
		return "", "", "", err
	}

	sigBytes, err := claimParams.Signer.Sign(sigHash)
	if err != nil {
		return "", "", "", err
	}

	tx.TxIn[0].Witness = onchain.GetCsvWitness(sigBytes.Serialize(), redeemScript)

	bytesBuffer := new(bytes.Buffer)

	err = tx.Serialize(bytesBuffer)
	if err != nil {
		return "", "", "", err
	}

	txHex := hex.EncodeToString(bytesBuffer.Bytes())

	return tx.TxHash().String(), txHex, newAddr, nil
}

func (l *Client) CreateCoopSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams, takerSigner swap.Signer) (txId, txHex, address string, error error) {
	refundAddr, err := l.NewAddress()
	if err != nil {
		return "", "", "", err
	}
	refundFee, err := l.GetRefundFee()
	if err != nil {
		return "", "", "", err
	}
	_, vout, err := l.bitcoinOnChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}
	spendingTx, sigHashBytes, redeemScript, err := l.bitcoinOnChain.PrepareSpendingTransaction(swapParams, claimParams, refundAddr, vout, 0, refundFee)
	if err != nil {
		return "", "", "", err
	}

	takerSig, err := takerSigner.Sign(sigHashBytes[:])
	if err != nil {
		return "", "", "", err
	}
	makerSig, err := claimParams.Signer.Sign(sigHashBytes[:])
	if err != nil {
		return "", "", "", err
	}

	spendingTx.TxIn[0].Witness = onchain.GetCooperativeWitness(takerSig.Serialize(), makerSig.Serialize(), redeemScript)

	bytesBuffer := new(bytes.Buffer)

	err = spendingTx.Serialize(bytesBuffer)
	if err != nil {
		return "", "", "", err
	}

	txHex = hex.EncodeToString(bytesBuffer.Bytes())

	return spendingTx.TxHash().String(), txHex, refundAddr, nil
}

// SetLabel labels a transaction with a given label.
// This makes it easier to audit the transactions from faraday.
// This is performed by LND's LabelTransaction RPC.
func (l *Client) SetLabel(txID, address, label string) error {
	txIDHash, err := chainhash.NewHashFromStr(txID)
	if err != nil {
		return err
	}
	_, err = l.walletClient.LabelTransaction(l.ctx,
		&walletrpc.LabelTransactionRequest{
			Txid:      txIDHash.CloneBytes(),
			Label:     label,
			Overwrite: true})
	return err
}

func (l *Client) GetOnchainBalance() (uint64, error) {
	res, err := l.lndClient.WalletBalance(l.ctx, &lnrpc.WalletBalanceRequest{})
	if err != nil {
		return 0, err
	}

	return uint64(res.TotalBalance), nil
}

func (l *Client) GetOutputScript(params *swap.OpeningParams) ([]byte, error) {
	return l.bitcoinOnChain.GetOutputScript(params)
}

func (l *Client) NewAddress() (string, error) {
	res, err := l.lndClient.NewAddress(l.ctx, &lnrpc.NewAddressRequest{Type: lnrpc.AddressType_WITNESS_PUBKEY_HASH})
	if err != nil {
		return "", err
	}
	return res.Address, nil
}

func (l *Client) GetRefundFee() (uint64, error) {
	return l.bitcoinOnChain.GetFee(250)
}

// GetFlatOpeningTXFee returns an estimated size for the opening transaction. This
// can be used to calculate the amount of the fee invoice and should cover most
// but not all cases. For an explanation of the estimation see comments of the
// onchain.EstimatedOpeningTxSize.
func (l *Client) GetFlatOpeningTXFee() (uint64, error) {
	return l.bitcoinOnChain.GetFee(onchain.EstimatedOpeningTxSize)
}

func (cl *Client) GetAsset() string {
	return ""
}

func (cl *Client) GetNetwork() string {
	return cl.bitcoinOnChain.GetChain().Name
}

type LndFeeEstimator struct {
	ctx       context.Context
	walletkit walletrpc.WalletKitClient
}

func NewLndFeeEstimator(ctx context.Context, walletkit walletrpc.WalletKitClient) *LndFeeEstimator {
	return &LndFeeEstimator{ctx: ctx, walletkit: walletkit}
}
