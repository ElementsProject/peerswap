package clightning

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	"github.com/elementsproject/glightning/glightning"
	"github.com/elementsproject/glightning/jrpc2"
	"github.com/elementsproject/peerswap/lightning"
	"github.com/elementsproject/peerswap/log"
	"github.com/elementsproject/peerswap/onchain"
	"github.com/elementsproject/peerswap/swap"
	"github.com/elementsproject/peerswap/version"
)

var _ swap.ClaimTracker = (*ClightningClient)(nil)

func (cl *ClightningClient) CreateOpeningTransaction(swapParams *swap.OpeningParams) (unpreparedTxHex, address, txId string, fee uint64, vout uint32, err error) {
	addr, err := cl.bitcoinChain.CreateOpeningAddress(swapParams, onchain.BitcoinCsv)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	outputs := []*glightning.Outputs{
		{
			Address: addr,
			Satoshi: swapParams.Amount,
		},
	}
	prepRes, err := cl.glightning.PrepareTx(outputs, &glightning.FeeRate{Directive: glightning.Urgent}, nil)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	// The transaction is only reserved, release the coins if anything fails.
	defer func() {
		if err == nil {
			return
		}
		if _, discardErr := cl.glightning.DiscardTx(prepRes.TxId); discardErr != nil {
			log.Infof("could not discard opening transaction %s: %v", prepRes.TxId, discardErr)
		}
	}()

	// Backwards compatibility layer. Since `v23.05`, `preparetx` returns a
	// psbt v2 instead of v0. We still want to support `v23.02` so we skip the
	// conversion of the psbt (from v2 to v0).
	isV2, err := version.CompareVersionStrings(cl.Version(), "v23.05")
	if err != nil {
		return "", "", "", 0, 0, err
	}
	if isV2 {
		res, err := cl.glightning.SetPSBTVersion(prepRes.Psbt, 0)
		if err != nil {
			return "", "", "", 0, 0, err
		}
		prepRes.Psbt = res.Psbt
	}

	fee, err = cl.bitcoinChain.GetFeeSatsFromTx(prepRes.Psbt, prepRes.UnsignedTx)
	if err != nil {
		return "", "", "", 0, 0, err
	}

	ok, vout, err := cl.bitcoinChain.GetVoutAndVerify(prepRes.UnsignedTx, swapParams)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	if !ok {
		return "", "", "", 0, 0, errors.New("opening transaction does not have the expected output")
	}
	return prepRes.UnsignedTx, addr, prepRes.TxId, fee, vout, nil
}

// openingTxBackend is the part of Core Lightning used to broadcast the opening
// transaction.
type openingTxBackend interface {
	ListTransactions() ([]glightning.Transaction, error)
	SendTx(txid string) (*glightning.TxResult, error)
}

// BroadcastOpeningTransaction signs and broadcasts the prepared opening
// transaction.
func (cl *ClightningClient) BroadcastOpeningTransaction(
	swapParams *swap.OpeningParams,
	txID, _ string,
	_ uint32,
) (finalTxID, finalTxHex string, err error) {
	return cl.broadcastOpeningTransaction(cl.glightning, swapParams, txID)
}

var errOpeningNotListed = errors.New("wallet does not list the opening transaction yet")

func (cl *ClightningClient) broadcastOpeningTransaction(
	backend openingTxBackend, swapParams *swap.OpeningParams, txID string,
) (string, string, error) {
	// Core Lightning forgets a prepared transaction once it has been sent, so
	// sending it again fails. Check first whether an earlier call succeeded.
	chain := cl.bitcoinChain
	known, err := findOpeningTransaction(backend, chain, swapParams)
	if err != nil {
		return "", "", fmt.Errorf("could not look up opening transaction: %w", err)
	}
	if known != nil {
		cl.unlistedOpenings.Delete(txID)
		return known.Hash, known.RawTx, nil
	}
	if _, accepted := cl.unlistedOpenings.Load(txID); accepted {
		return "", "", errOpeningNotListed
	}

	sent, sendErr := backend.SendTx(txID)
	if sendErr == nil {
		if cl.hasFinalOpeningTx(sent) {
			return sent.TxId, sent.SignedTx, nil
		}
		// Keep the acceptance even if the next wallet lookup fails.
		cl.unlistedOpenings.Store(txID, struct{}{})
	} else {
		var rpcErr *jrpc2.RpcError
		if !errors.As(sendErr, &rpcErr) {
			return "", "", sendErr
		}
	}

	known, err = findOpeningTransaction(backend, chain, swapParams)
	if err != nil {
		return "", "", fmt.Errorf("look up opening transaction after txsend: %w", err)
	}
	if known != nil {
		cl.unlistedOpenings.Delete(txID)
		return known.Hash, known.RawTx, nil
	}
	if sendErr != nil {
		return "", "", fmt.Errorf("%w: %w", swap.ErrOpeningTxRejected, sendErr)
	}
	return "", "", errOpeningNotListed
}

// txsend can return unsigned bytes. If signing changed the ID, wait for
// the final wallet transaction before deriving the claim outpoint.
func (cl *ClightningClient) hasFinalOpeningTx(sent *glightning.TxResult) bool {
	if sent == nil {
		return false
	}
	id, err := cl.bitcoinChain.TxIdFromHex(sent.SignedTx)
	return err == nil && id == sent.TxId
}

// findOpeningTransaction returns the wallet transaction that pays the opening
// output, or nil. The script is unique to the swap. The id is not used because
// signing a nested segwit input changes it.
func findOpeningTransaction(
	backend openingTxBackend,
	chain *onchain.BitcoinOnChain,
	swapParams *swap.OpeningParams,
) (*glightning.Transaction, error) {
	txs, err := backend.ListTransactions()
	if err != nil {
		return nil, err
	}
	for i := range txs {
		ok, _, err := chain.GetVoutAndVerify(txs[i].RawTx, swapParams)
		if err != nil {
			// An unrelated transaction that can not be decoded.
			continue
		}
		if ok {
			return &txs[i], nil
		}
	}
	return nil, nil
}

// PublishRawTransaction broadcasts a signed transaction.
func (cl *ClightningClient) PublishRawTransaction(txHex string) error {
	_, err := cl.gbitcoin.SendRawTx(txHex)
	return err
}

// GetTxConfirmations returns the confirmations of a wallet transaction, or 0 if
// it is unconfirmed or unknown.
func (cl *ClightningClient) GetTxConfirmations(txID string, _ uint32) (uint32, error) {
	txs, err := cl.glightning.ListTransactions()
	if err != nil {
		return 0, err
	}
	for _, tx := range txs {
		if tx.Hash != txID {
			continue
		}
		if tx.Blockheight == 0 {
			return 0, nil
		}
		info, err := cl.glightning.GetInfo()
		if err != nil {
			return 0, err
		}
		return confirmedTxDepth(info.Blockheight, tx.Blockheight)
	}
	return 0, nil
}

func confirmedTxDepth(tip, height uint) (uint32, error) {
	if tip < height {
		return 1, nil
	}
	confirmations := tip - height + 1
	if confirmations > math.MaxUint32 {
		return 0, fmt.Errorf("confirmation count %d exceeds uint32", confirmations)
	}
	return uint32(confirmations), nil
}

// GetClaimConfirmations returns the confirmations of a claim, or 0 if it is
// unconfirmed or unknown.
func (cl *ClightningClient) GetClaimConfirmations(claim *swap.ClaimTx) (uint32, error) {
	return cl.GetTxConfirmations(claim.TxID, claim.StartingHeight)
}

// GetClaimTxHex returns a claim that the wallet or the mempool of bitcoind
// knows, or "".
func (cl *ClightningClient) GetClaimTxHex(claim *swap.ClaimTx) (string, error) {
	txs, err := cl.glightning.ListTransactions()
	if err != nil {
		return "", err
	}
	for _, tx := range txs {
		if tx.Hash == claim.TxID {
			return tx.RawTx, nil
		}
	}
	// Core Lightning only lists a claim once it is confirmed.
	txHex, err := cl.gbitcoin.GetRawtransaction(claim.TxID)
	var rpcErr *jrpc2.RpcError
	if errors.As(err, &rpcErr) && rpcErr.Code == rpcInvalidAddressOrKey {
		return "", nil
	}
	return txHex, err
}

// rpcInvalidAddressOrKey is the error code of bitcoind for an unknown
// transaction.
const rpcInvalidAddressOrKey = -5

func (cl *ClightningClient) CreatePreimageSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams) (txId, txHex, address string, err error) {

	_, vout, err := cl.bitcoinChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}

	newAddr, err := cl.glightning.NewAddr()
	if err != nil {
		return "", "", "", err
	}

	tx, sigHash, redeemScript, err := cl.bitcoinChain.PrepareSpendingTransaction(swapParams, claimParams, newAddr, vout, 0, 0)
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

	txHex = hex.EncodeToString(bytesBuffer.Bytes())

	return tx.TxHash().String(), txHex, newAddr, nil
}

func (cl *ClightningClient) CreateCsvSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams) (txId, txHex, address string, error error) {
	newAddr, err := cl.glightning.NewAddr()
	if err != nil {
		return "", "", "", err
	}

	_, vout, err := cl.bitcoinChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}

	tx, sigHash, redeemScript, err := cl.bitcoinChain.PrepareSpendingTransaction(swapParams, claimParams, newAddr, vout, onchain.BitcoinCsv, 0)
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

	txHex = hex.EncodeToString(bytesBuffer.Bytes())

	return tx.TxHash().String(), txHex, newAddr, nil
}

func (cl *ClightningClient) CreateCoopSpendingTransaction(swapParams *swap.OpeningParams, claimParams *swap.ClaimParams, takerSigner swap.Signer) (txId, txHex, address string, error error) {
	refundAddr, err := cl.NewAddress()
	if err != nil {
		return "", "", "", err
	}
	refundFee, err := cl.GetRefundFee()
	if err != nil {
		return "", "", "", err
	}
	_, vout, err := cl.bitcoinChain.GetVoutAndVerify(claimParams.OpeningTxHex, swapParams)
	if err != nil {
		return "", "", "", err
	}
	spendingTx, sigHashBytes, redeemScript, err := cl.bitcoinChain.PrepareSpendingTransaction(swapParams, claimParams, refundAddr, vout, 0, refundFee)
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

func (cl *ClightningClient) SetLabel(txID, address, label string) error {
	// todo implement
	// This function assigns an identifiable label to the target transaction based on the txid.
	// Currently no such functionality is available, so it has not been implemented.
	return nil
}

func (cl *ClightningClient) NewAddress() (string, error) {
	newAddr, err := cl.glightning.NewAddr()
	if err != nil {
		return "", err
	}
	return newAddr, nil
}

func (cl *ClightningClient) GetOutputScript(params *swap.OpeningParams) ([]byte, error) {
	return cl.bitcoinChain.GetOutputScript(params)
}

func (cl *ClightningClient) GetRefundFee() (uint64, error) {
	// todo correct size estimation
	return cl.bitcoinChain.GetFee(250)
}

func (cl *ClightningClient) GetOnchainBalance() (uint64, error) {
	funds, err := cl.glightning.ListFunds()
	if err != nil {
		return 0, err
	}

	var totalBalance uint64
	for _, output := range funds.Outputs {
		totalBalance += output.AmountMilliSatoshi.MSat() / 1000
	}
	return totalBalance, nil
}

// GetFlatOpeningTXFee returns an estimated size for the opening transaction. This
// can be used to calculate the amount of the fee invoice and should cover most
// but not all cases. For an explanation of the estimation see comments of the
// onchain.EstimatedOpeningTxSize.
func (cl *ClightningClient) GetFlatOpeningTXFee() (uint64, error) {
	return cl.bitcoinChain.GetFee(onchain.EstimatedOpeningTxSize)
}

func (cl *ClightningClient) GetAsset() string {
	return ""
}

func (cl *ClightningClient) GetNetwork() string {
	return cl.bitcoinChain.GetChain().Name
}
