package swap

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/elementsproject/peerswap/log"
	"github.com/elementsproject/peerswap/premium"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/elementsproject/peerswap/isdev"
	"github.com/elementsproject/peerswap/labels"
	"github.com/elementsproject/peerswap/lightning"
	"github.com/elementsproject/peerswap/messages"
)

type CheckRequestWrapperAction struct {
	next Action
}

func (a CheckRequestWrapperAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if !services.policy.NewSwapsAllowed() {
		swap.LastErr = errors.New("swaps are disabled")
		swap.CancelMessage = "swaps are disabled"
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if swap.GetChain() == l_btc_chain && !services.liquidEnabled {
		swap.LastErr = errors.New("lbtc swaps are not supported")
		swap.CancelMessage = "lbtc swaps are not supported"
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if swap.GetChain() == btc_chain && !services.bitcoinEnabled {
		swap.LastErr = errors.New("btc swaps are not supported")
		swap.CancelMessage = "btc swaps are not supported"
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if swap.GetProtocolVersion() != PEERSWAP_PROTOCOL_VERSION {
		swap.CancelMessage = "incompatible peerswap version"
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if swap.GetAmount()*1000 < services.policy.GetMinSwapAmountMsat() {
		swap.CancelMessage = ErrMinimumSwapSize(services.policy.GetMinSwapAmountMsat()).Error()
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	_, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	if swap.GetAsset() != "" && swap.GetAsset() != wallet.GetAsset() {
		swap.CancelMessage = fmt.Sprintf("invalid liquid asset %s", swap.GetAsset())
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if swap.GetNetwork() != "" && swap.GetNetwork() != wallet.GetNetwork() {
		swap.CancelMessage = fmt.Sprintf("invalid bitcoin network %s", swap.GetNetwork())
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(errors.New(swap.CancelMessage))
	}

	if !services.policy.IsPeerAllowed(swap.PeerNodeId) {
		swap.CancelMessage = fmt.Sprintf("peer %s not allowed to request swaps", swap.PeerNodeId)
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(PeerNotAllowedError(swap.PeerNodeId))
	}

	if services.policy.IsPeerSuspicious(swap.PeerNodeId) {
		swap.CancelMessage = fmt.Sprintf("peer %s not allowed to request swaps", swap.PeerNodeId)
		services.requestedSwapsStore.Add(swap.PeerNodeId, RequestedSwap{
			Asset:           swap.GetChain(),
			AmountSat:       swap.GetAmount(),
			Type:            swap.GetType(),
			RejectionReason: swap.CancelMessage,
		})
		return swap.HandleError(PeerIsSuspiciousError(swap.PeerNodeId))
	}

	// Call next Action
	return a.next.Execute(services, swap)
}

// todo check for policy / balance
// SwapInReceiverInitAction creates the swap-in process
type SwapInReceiverInitAction struct{}

// setPaymentWindowAnchor runs before the taker public key is sent to the peer.
// A later anchor could let a peer age its opening output before our clock starts.
func setPaymentWindowAnchor(services *SwapServices, swap *SwapData) error {
	if swap.GetChain() != btc_chain && swap.GetProtocolVersion() != PEERSWAP_PROTOCOL_VERSION {
		return nil
	}

	onchain, _, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return err
	}
	height, err := onchain.GetBlockHeight()
	if err != nil {
		return err
	}
	swap.StartingBlockHeight = height
	swap.StartingBlockHeightSet = true
	return nil
}

func (s *SwapInReceiverInitAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if err := setPaymentWindowAnchor(services, swap); err != nil {
		return swap.HandleError(err)
	}

	var (
		premiumValue int64
		err          error
	)
	if swap.GetChain() == l_btc_chain {
		premiumValue, err = services.ps.Compute(swap.PeerNodeId, premium.LBTC, premium.SwapIn, swap.GetAmount())
		if err != nil {
			return swap.HandleError(err)
		}
	} else {
		premiumValue, err = services.ps.Compute(swap.PeerNodeId, premium.BTC, premium.SwapIn, swap.GetAmount())
		if err != nil {
			return swap.HandleError(err)
		}
	}
	if amountWithPremium(swap.GetAmount(), premiumValue) == 0 {
		return swap.HandleError(errSwapPremium)
	}
	agreementMessage := &SwapInAgreementMessage{
		ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
		SwapId:          swap.GetId(),
		Pubkey:          hex.EncodeToString(swap.GetPrivkey().PubKey().SerializeCompressed()),
		Premium:         premiumValue,
	}
	swap.SwapInAgreement = agreementMessage

	nextMessage, nextMessageType, err := MarshalPeerswapMessage(agreementMessage)
	if err != nil {
		return swap.HandleError(err)
	}
	swap.NextMessage = nextMessage
	swap.NextMessageType = nextMessageType

	toCtx, cancel := context.WithCancel(context.Background())
	swap.toCancel = cancel
	services.toService.addNewTimeOut(toCtx, 10*time.Minute, swap.GetId().String())

	return Event_ActionSucceeded
}

func (s *SwapData) HandleError(err error) EventType {
	s.LastErr = err
	if err != nil {
		s.LastErrString = err.Error()
	}
	if s.CancelMessage == "" {
		s.CancelMessage = s.LastErrString
	}
	return Event_ActionFailed
}

// ClaimSwapTransactionWithPreimageAction signs the taker claim after payment.
type ClaimSwapTransactionWithPreimageAction struct{}

func (s *ClaimSwapTransactionWithPreimageAction) Execute(services *SwapServices, swap *SwapData) EventType {
	err := prepareClaim(services, swap, func(wallet Wallet) (string, string, string, error) {
		return wallet.CreatePreimageSpendingTransaction(swap.GetOpeningParams(), swap.GetClaimParams())
	})
	if err != nil {
		log.Infof("Retrying preimage claim: %v", err)
		scheduleTransactionRetry(services, swap)
		return NoOp
	}
	return Event_ActionSucceeded
}

type CheckPremiumAmount struct {
	next Action
}

func (v *CheckPremiumAmount) Execute(services *SwapServices, swap *SwapData) EventType {
	// Recovery can resume here without validating a new message.
	if swap.SwapInAgreement != nil && swap.SwapInRequest != nil {
		if swap.GetOpeningTXAmount() == 0 {
			return swap.HandleError(errSwapPremium)
		}
		if swap.SwapInAgreement.Premium > swap.SwapInRequest.PremiumLimit {
			return swap.HandleError(fmt.Errorf("premium amt too high: %d, limit : %d",
				swap.SwapInAgreement.Premium, swap.SwapInRequest.PremiumLimit))
		}
		return v.next.Execute(services, swap)
	} else if swap.SwapOutAgreement != nil && swap.SwapOutRequest != nil {
		if swap.GetClaimAmount() == 0 {
			return swap.HandleError(errSwapPremium)
		}
		if swap.SwapOutAgreement.Premium > swap.SwapOutRequest.PremiumLimit {
			return swap.HandleError(fmt.Errorf("premium amt too high: %d, limit : %d",
				swap.SwapOutAgreement.Premium, swap.SwapOutRequest.PremiumLimit))
		}
		return v.next.Execute(services, swap)
	}
	return swap.HandleError(errors.New("missing matching swap request or agreement"))
}

// scheduleTransactionRetry sends Event_OnTimeout after a short delay. It
// replaces a timeout that is still pending.
func scheduleTransactionRetry(services *SwapServices, swap *SwapData) {
	if swap.toCancel != nil {
		swap.toCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	swap.toCancel = cancel
	services.toService.addNewTimeOut(ctx, transactionRetryInterval, swap.GetId().String())
}

// CreateOpeningTransaction prepares the opening transaction and everything that
// is needed to refund it. It does not broadcast a Bitcoin transaction. The state
// machine stores the swap before it enters the next state.
type CreateOpeningTransaction struct{}

// Execute prepares the opening transaction unless the swap already has one.
func (c *CreateOpeningTransaction) Execute(services *SwapServices, swap *SwapData) EventType {
	txWatcher, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	if swap.OpeningTxBroadcasted != nil {
		return Event_ActionSucceeded
	}
	if !validSwapAmount(swap.GetClaimAmount()) || !validSwapAmount(swap.GetOpeningTXAmount()) {
		return swap.HandleError(errSwapAmount)
	}

	// The height must precede the confirmation of the opening transaction. Get
	// it first, because nothing may fail once the wallet has spent coins.
	startingHeight, err := txWatcher.GetBlockHeight()
	if err != nil {
		return swap.HandleError(err)
	}

	return prepareOpeningTransaction(services, swap, wallet, startingHeight)
}

func prepareOpeningTransaction(services *SwapServices, swap *SwapData, wallet Wallet, startingHeight uint32) EventType {
	preimage, err := lightning.GetPreimage()
	if err != nil {
		return swap.HandleError(err)
	}
	swap.ClaimPreimage = hex.EncodeToString(preimage[:])

	policy, err := swap.getTimelockPolicy()
	if err != nil {
		return swap.HandleError(err)
	}

	// Construct memo
	memo := fmt.Sprintf("peerswap %s %s %s %s", swap.GetChain(), INVOICE_CLAIM, swap.GetScidInBoltFormat(), swap.GetId())
	payreq, err := services.lightning.GetPayreq(swap.GetClaimAmount()*1000, preimage.String(), swap.GetId().String(), memo, INVOICE_CLAIM, swap.GetInvoiceExpiry(), swap.GetInvoiceCltv())
	if err != nil {
		return swap.HandleError(err)
	}

	var blindingKey *btcec.PrivateKey
	var blindingKeyHex string
	if swap.GetChain() == l_btc_chain {
		blindingKey = swap.GetOpeningParams().BlindingKey
		blindingKeyHex = hex.EncodeToString(blindingKey.Serialize())
	}

	// Create the opening transaction
	txHex, address, txId, _, vout, err := wallet.CreateOpeningTransaction(&OpeningParams{
		TakerPubkey:      swap.GetTakerPubkey(),
		MakerPubkey:      swap.GetMakerPubkey(),
		ClaimPaymentHash: preimage.Hash().String(),
		Amount:           swap.GetOpeningTXAmount(),
		CSV:              policy.CSV,
		BlindingKey:      blindingKey,
	})
	if err != nil {
		return swap.HandleError(err)
	}

	swap.StartingBlockHeight = startingHeight
	if swap.GetChain() == l_btc_chain && swap.GetProtocolVersion() == PEERSWAP_PROTOCOL_VERSION {
		swap.StartingBlockHeightSet = true
	}

	swap.OpeningTxHex = txHex
	swap.OpeningAddress = address
	swap.OpeningTxPending = true
	swap.OpeningTxBroadcasted = &OpeningTxBroadcastedMessage{
		SwapId:      swap.GetId(),
		Payreq:      payreq,
		TxId:        txId,
		ScriptOut:   vout,
		BlindingKey: blindingKeyHex,
	}

	return Event_ActionSucceeded
}

// PublishOpeningTransaction runs after the FSM has saved the refund data.
// An error response cannot prove that a preceding attempt did not succeed.
type PublishOpeningTransaction struct{}

// Execute resumes a prepared opening or reuses a previously published one.
func (p *PublishOpeningTransaction) Execute(services *SwapServices, swap *SwapData) EventType {
	if swap.OpeningTxBroadcasted == nil {
		return swap.HandleError(errors.New("missing opening transaction"))
	}
	if swap.OpeningTxPending {
		if err := publishOpening(services, swap); err != nil {
			log.Infof("[Swap:%s] opening transaction still pending, retrying: %v", swap.GetId().Short(), err)
			scheduleTransactionRetry(services, swap)
			return NoOp
		}
		swap.OpeningTxPending = false
	}

	nextMessage, nextMessageType, err := MarshalPeerswapMessage(swap.OpeningTxBroadcasted)
	if err != nil {
		log.Infof("[Swap:%s] cannot encode opening message: %v", swap.GetId().Short(), err)
		scheduleTransactionRetry(services, swap)
		return NoOp
	}

	swap.NextMessage = nextMessage
	swap.NextMessageType = nextMessageType

	return Event_ActionSucceeded
}

func publishOpening(services *SwapServices, swap *SwapData) error {
	_, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return err
	}
	txID, txHex, err := wallet.BroadcastOpeningTransaction(
		swap.GetOpeningParams(), swap.OpeningTxBroadcasted.TxId, swap.OpeningTxHex, swap.StartingBlockHeight,
	)
	if err != nil {
		return err
	}
	swap.OpeningTxBroadcasted.TxId = txID
	swap.OpeningTxHex = txHex
	if err := wallet.SetLabel(txID, swap.OpeningAddress, labels.Opening(swap.GetId().Short())); err != nil {
		log.Infof("Error labeling opening transaction %s: %v", txID, err)
	}
	return nil
}

type StopSendMessageWithRetryWrapperAction struct {
	next Action
}

func (a StopSendMessageWithRetryWrapperAction) Execute(services *SwapServices, swap *SwapData) EventType {
	// Stop sending repeated messages
	services.messengerManager.RemoveSender(swap.GetId().String())

	// Call next Action
	return a.next.Execute(services, swap)
}

// AwaitPaymentOrCsvAction checks if the invoice has been paid
type AwaitPaymentOrCsvAction struct{}

// todo this will never throw an error
func (w *AwaitPaymentOrCsvAction) Execute(services *SwapServices, swap *SwapData) EventType {
	onchain, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	// invoice payment part
	services.lightning.AddPaymentNotifier(swap.GetId().String(), swap.OpeningTxBroadcasted.Payreq, INVOICE_CLAIM)

	// csv part
	policy, err := swap.getTimelockPolicy()
	if err != nil {
		return swap.HandleError(err)
	}
	wantScript, err := wallet.GetOutputScript(swap.GetOpeningParams())
	if err != nil {
		return swap.HandleError(err)
	}

	onchain.AddWaitForCsvTx(
		swap.GetId().String(),
		swap.OpeningTxBroadcasted.TxId,
		swap.OpeningTxBroadcasted.ScriptOut,
		swap.StartingBlockHeight,
		policy.CSV,
		wantScript,
	)
	return NoOp
}

// AwaitFeeInvoicePayment adds the opening tx to the txwatcher
type AwaitFeeInvoicePayment struct{}

func (w *AwaitFeeInvoicePayment) Execute(services *SwapServices, swap *SwapData) EventType {
	// invoice payment part
	services.lightning.AddPaymentNotifier(swap.GetId().String(), swap.SwapOutAgreement.Payreq, INVOICE_FEE)
	return NoOp
}

// AwaitCsvAction adds the opening tx to the txwatcher
type AwaitCsvAction struct{}

// todo this will never throw an error
func (w *AwaitCsvAction) Execute(services *SwapServices, swap *SwapData) EventType {
	onchain, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	policy, err := swap.getTimelockPolicy()
	if err != nil {
		return swap.HandleError(err)
	}
	wantScript, err := wallet.GetOutputScript(swap.GetOpeningParams())
	if err != nil {
		return swap.HandleError(err)
	}

	onchain.AddWaitForCsvTx(
		swap.GetId().String(),
		swap.OpeningTxBroadcasted.TxId,
		swap.OpeningTxBroadcasted.ScriptOut,
		swap.StartingBlockHeight,
		policy.CSV,
		wantScript,
	)
	return NoOp
}

type SetBlindingKeyActionWrapper struct {
	next Action
}

func (a *SetBlindingKeyActionWrapper) Execute(services *SwapServices, swap *SwapData) EventType {
	// Set the blinding key for opening transaction if we do a liquid swap
	if swap.GetChain() == l_btc_chain {
		blindingKey, err := btcec.NewPrivateKey()
		if err != nil {
			return swap.HandleError(err)
		}
		swap.BlindingKeyHex = hex.EncodeToString(blindingKey.Serialize())
	}
	return a.next.Execute(services, swap)
}

// CreateSwapOutFromRequestAction creates the swap-out process and prepares the opening transaction
type CreateSwapOutFromRequestAction struct{}

func (c *CreateSwapOutFromRequestAction) Execute(services *SwapServices, swap *SwapData) EventType {
	_, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	openingFee, err := wallet.GetFlatOpeningTXFee()
	if err != nil {
		swap.LastErr = err
		return swap.HandleError(err)
	}

	// Check if onchain balance is sufficient for swap + fees
	walletBalance, err := wallet.GetOnchainBalance()
	if err != nil {
		return swap.HandleError(err)
	}
	if walletBalance < swap.GetAmount()+openingFee {
		return swap.HandleError(errors.New("insufficient walletbalance"))
	}

	// Construct memo
	memo := fmt.Sprintf("peerswap %s %s %s %s", swap.GetChain(), INVOICE_FEE, swap.GetScidInBoltFormat(), swap.GetId())

	// Generate Preimage
	feepreimage, err := lightning.GetPreimage()
	if err != nil {
		return swap.HandleError(err)
	}
	feeInvoice, err := services.lightning.GetPayreq(openingFee*1000, feepreimage.String(), swap.GetId().String(), memo, INVOICE_FEE, 600, 0)
	if err != nil {
		return swap.HandleError(err)
	}
	var premiumValue int64
	if swap.GetChain() == l_btc_chain {
		premiumValue, err = services.ps.Compute(swap.PeerNodeId, premium.LBTC, premium.SwapOut, swap.GetAmount())
		if err != nil {
			return swap.HandleError(err)
		}
	} else {
		premiumValue, err = services.ps.Compute(swap.PeerNodeId, premium.BTC, premium.SwapOut, swap.GetAmount())
		if err != nil {
			return swap.HandleError(err)
		}
	}

	if amountWithPremium(swap.GetAmount(), premiumValue) == 0 {
		return swap.HandleError(errSwapPremium)
	}
	message := &SwapOutAgreementMessage{
		ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
		SwapId:          swap.GetId(),
		Pubkey:          hex.EncodeToString(swap.GetPrivkey().PubKey().SerializeCompressed()),
		Payreq:          feeInvoice,
		Premium:         premiumValue,
	}
	swap.SwapOutAgreement = message

	nextMessage, nextMessageType, err := MarshalPeerswapMessage(message)
	if err != nil {
		return swap.HandleError(err)
	}
	swap.NextMessage = nextMessage
	swap.NextMessageType = nextMessageType

	toCtx, cancel := context.WithCancel(context.Background())
	swap.toCancel = cancel
	services.toService.addNewTimeOut(toCtx, 10*time.Minute, swap.GetId().String())

	return Event_ActionSucceeded
}

// ClaimSwapTransactionWithCsv spends the opening transaction with a signature
type ClaimSwapTransactionWithCsv struct{}

func (c *ClaimSwapTransactionWithCsv) Execute(services *SwapServices, swap *SwapData) EventType {
	err := prepareClaim(services, swap, func(wallet Wallet) (string, string, string, error) {
		return wallet.CreateCsvSpendingTransaction(swap.GetOpeningParams(), swap.GetClaimParams())
	})
	if err != nil {
		log.Infof("Retrying CSV refund: %v", err)
		scheduleTransactionRetry(services, swap)
		return NoOp
	}
	return Event_ActionSucceeded
}

// ClaimSwapTransactionCoop spends the opening transaction with maker and taker Signatures
type ClaimSwapTransactionCoop struct{}

func (c *ClaimSwapTransactionCoop) Execute(services *SwapServices, swap *SwapData) EventType {
	err := prepareClaim(services, swap, func(wallet Wallet) (string, string, string, error) {
		if swap.CoopClose == nil {
			return "", "", "", errors.New("missing key of the peer")
		}
		takerKeyBytes, err := hex.DecodeString(swap.CoopClose.Privkey)
		if err != nil {
			return "", "", "", err
		}
		takerKey, _ := btcec.PrivKeyFromBytes(takerKeyBytes)
		return wallet.CreateCoopSpendingTransaction(
			swap.GetOpeningParams(),
			swap.GetClaimParams(),
			&Secp256k1Signer{key: takerKey},
		)
	})
	if err != nil {
		return swap.HandleError(err)
	}
	return Event_ActionSucceeded
}

// SendCancelAction sends a cancel message to the swap peer
type SendCancelAction struct{}

func (s *SendCancelAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if swap.LastErr != nil {
		log.Debugf("[FSM] Canceling because of %s", swap.LastErr.Error())
	}
	messenger := services.messenger

	msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
		SwapId:  swap.GetId(),
		Message: swap.CancelMessage,
	})
	if err != nil {
		return swap.HandleError(err)
	}

	err = messenger.SendMessage(swap.PeerNodeId, msgBytes, msgType)
	if err != nil {
		return swap.HandleError(err)
	}
	return Event_ActionSucceeded
}

// TakerSendPrivkeyAction builds the sighash to send the maker for cooperatively closing the swap
type TakerSendPrivkeyAction struct{}

func (s *TakerSendPrivkeyAction) Execute(services *SwapServices, swap *SwapData) EventType {
	// Once the invoice is validated, check payment status independently of
	// confirmation state. An RPC error is not proof that payment failed.
	if swap.ClaimPreimage != "" || swap.ClaimPaymentHash != "" {
		if event, recovered := recoverClaimPayment(services, swap); recovered {
			if event == Event_ActionSucceeded {
				return Event_OnClaimInvoicePaid
			}
			return event
		}
	}
	privkeystring := hex.EncodeToString(swap.PrivkeyBytes)
	nextMessage, nextMessageType, err := MarshalPeerswapMessage(&CoopCloseMessage{
		SwapId:  swap.GetId(),
		Message: swap.CancelMessage,
		Privkey: privkeystring,
	})
	if err != nil {
		return swap.HandleError(err)
	}
	swap.NextMessage = nextMessage
	swap.NextMessageType = nextMessageType

	return Event_ActionSucceeded
}

// TakerSendCoopCloseAction also checks recovery of a persisted, unsent refund
// message. Older versions may have prepared it while a payment was in flight.
type TakerSendCoopCloseAction struct{}

// Execute rechecks the payment before sending the cooperative-close key.
func (s *TakerSendCoopCloseAction) Execute(services *SwapServices, swap *SwapData) EventType {
	event := (&TakerSendPrivkeyAction{}).Execute(services, swap)
	if event != Event_ActionSucceeded {
		return event
	}
	return (&SendMessageAction{}).Execute(services, swap)
}

// CreateSwapRequestAction creates the swap data
type CreateSwapRequestAction struct{}

// Execute anchors the payment deadline before preparing the request.
func (a *CreateSwapRequestAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if err := setPaymentWindowAnchor(services, swap); err != nil {
		return swap.HandleError(err)
	}

	nextMessage, nextMessageType, err := MarshalPeerswapMessage(swap.GetRequest())
	if err != nil {
		return swap.HandleError(err)
	}

	swap.NextMessage = nextMessage
	swap.NextMessageType = nextMessageType

	toCtx, cancel := context.WithCancel(context.Background())
	swap.toCancel = cancel
	services.toService.addNewTimeOut(toCtx, 10*time.Minute, swap.GetId().String())

	return Event_ActionSucceeded
}

type SendMessageAction struct{}

func (s *SendMessageAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if swap.NextMessage == nil {
		return swap.HandleError(errors.New("swap.NextMessage is nil"))
	}

	err := services.messenger.SendMessage(swap.PeerNodeId, swap.NextMessage, swap.NextMessageType)
	if err != nil {
		return swap.HandleError(err)
	}
	return Event_ActionSucceeded
}

type SendMessageWithRetryAction struct{}

func (s *SendMessageWithRetryAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if swap.NextMessage == nil {
		return swap.HandleError(errors.New("swap.NextMessage is nil"))
	}

    // Send message repeated as we really want the message to be received at some point!
    // In fast_test builds, lower the retry interval to speed up tests.
    retryDur := 10 * time.Second
    if isdev.FastTests() {
        retryDur = 1 * time.Second
    }
    rm := messages.NewRedundantMessenger(services.messenger, retryDur)
	err := services.messengerManager.AddSender(swap.GetId().String(), rm)
	if err != nil {
		return swap.HandleError(err)
	}
	rm.SendMessage(swap.PeerNodeId, swap.NextMessage, swap.NextMessageType)

	return Event_ActionSucceeded
}

// PayFeeInvoiceAction checks the feeinvoice and pays it
type PayFeeInvoiceAction struct{}

func (r *PayFeeInvoiceAction) Execute(services *SwapServices, swap *SwapData) EventType {
	_, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}

	ll := services.lightning

	_, msatAmt, _, err := ll.DecodePayreq(swap.SwapOutAgreement.Payreq)
	if err != nil {
		return swap.HandleError(err)
	}

	sp, err := ll.SpendableMsat(swap.SwapOutRequest.Scid)
	if err != nil {
		return swap.HandleError(err)
	}

	// Calculate the total required balance
	// This includes the swap amount (multiplied by 1000 to convert from sat to msat)
	// plus the fee in millisatoshis
	requiredBalance := swap.SwapOutRequest.Amount*1000 + msatAmt

	// Check if the spendable balance (sp) is sufficient
	if sp < requiredBalance {
		return swap.HandleError(fmt.Errorf("not enough spendable msat: %d, expected: %d", sp, requiredBalance))
	}

	// Probe the payment to check if it's possible
	success, failureReason, err := ll.ProbePayment(swap.SwapOutRequest.Scid, requiredBalance)
	if err != nil {
		return swap.HandleError(err)
	}
	if !success {
		return swap.HandleError(fmt.Errorf("the prepayment probe was unsuccessful: %s", failureReason))
	}

	swap.OpeningTxFee = msatAmt / 1000

	expectedFee, err := wallet.GetFlatOpeningTXFee()
	if err != nil {
		swap.LastErr = err
		return swap.HandleError(err)
	}

	maxExpected := uint64((float64(expectedFee) * 3))

	// if the fee invoice is larger than what we would expect, don't pay
	if swap.OpeningTxFee > maxExpected {
		return swap.HandleError(errors.New(fmt.Sprintf("Fee is too damn high. Max expected: %v Received %v", maxExpected, swap.OpeningTxFee)))
	}

	preimage, err := ll.PayInvoiceViaChannel(swap.SwapOutAgreement.Payreq, swap.GetScid())
	if err != nil {
		return swap.HandleError(err)
	}
	swap.FeePreimage = preimage
	return Event_ActionSucceeded
}

type AwaitTxConfirmationAction struct{}

func validateClaimInvoice(paymentAmountMsat uint64, finalCLTVDelta int64, claimAmountSat uint64, policy timelockPolicy) error {
	if !validSwapAmount(claimAmountSat) {
		return errSwapAmount
	}
	if finalCLTVDelta < 0 || uint64(finalCLTVDelta) > policy.InvoiceFinalCLTV {
		return fmt.Errorf(
			"unsafe invoice cltv: %d, maximum: %d",
			finalCLTVDelta, policy.InvoiceFinalCLTV,
		)
	}
	if paymentAmountMsat != claimAmountSat*1000 {
		return fmt.Errorf(
			"invoice amount does not equal swap amount, invoice amount: %d msat, swap amount: %d sat",
			paymentAmountMsat,
			claimAmountSat,
		)
	}
	return nil
}

func checkPaymentWindow(swap *SwapData, currentHeight uint32, policy timelockPolicy) error {
	if !swap.StartingBlockHeightSet {
		return errors.New("could not get starting block height of the swap")
	}
	if currentHeight < swap.StartingBlockHeight {
		return fmt.Errorf(
			"current block height %d is below swap starting height %d",
			currentHeight,
			swap.StartingBlockHeight,
		)
	}
	deadline := uint64(swap.StartingBlockHeight) + uint64(policy.PaymentWindow)
	if uint64(currentHeight) >= deadline {
		return fmt.Errorf(
			"claim payment deadline exceeded: current height %d, deadline %d",
			currentHeight,
			deadline,
		)
	}
	return nil
}

// todo this will not ever throw an error
func (t *AwaitTxConfirmationAction) Execute(services *SwapServices, swap *SwapData) EventType {
	// This is a state that could be called on recovery and needs to be
	// idempotent.

	// Get the onchain services (depends on the chain).
	txWatcher, wallet, _, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}
	policy, err := swap.getTimelockPolicy()
	if err != nil {
		return swap.HandleError(err)
	}
	if swap.OpeningTxHex != "" {
		// The confirmation is persisted before payment starts. On recovery,
		// follow any existing payment before applying new-payment limits.
		return Event_OnTxConfirmed
	}
	if !policy.AllowNewClaimPayment {
		return swap.HandleError(errors.New("claim payments are disabled for legacy swaps"))
	}

	// First check the preconditions, invoice min_final_cltv_expiry needs to be
	// is a safe range. Safe means that the payee can not hodl the htlc to an
	// overlap with the on-chain htlc in a way that the payee can claim a refund
	// on-chain before they accept the payment htlc.
	paymentHash, amountMsat, finalCLTVDelta, err := services.lightning.DecodePayreq(swap.OpeningTxBroadcasted.Payreq)
	if err != nil {
		return swap.HandleError(err)
	}

	if err := validateClaimInvoice(amountMsat, finalCLTVDelta, swap.GetClaimAmount(), policy); err != nil {
		return swap.HandleError(err)
	}

	// Bind the payment hash to the swap (this is legacy code)
	swap.ClaimPaymentHash = paymentHash

	// Check that we have a starting block height set. This is to
	// ensure safety across restarts. If it is not set we better
	// cancel the swap.
	// Check if we already passed our safety limit and fail early.
	// This is a shortcut for recovery scenarios where we already are
	// above our safety limit.
	height, err := txWatcher.GetBlockHeight()
	if err != nil {
		return swap.HandleError(fmt.Errorf(
			"could not get block height.",
		))
	}

	if err := checkPaymentWindow(swap, height, policy); err != nil {
		return swap.HandleError(err)
	}

	// We have to extract and add the script to the watcher for LND
	wantScript, err := wallet.GetOutputScript(swap.GetOpeningParams())
	if err != nil {
		return swap.HandleError(err)
	}

	txWatcher.AddWaitForConfirmationTx(
		swap.GetId().String(),
		swap.OpeningTxBroadcasted.TxId,
		swap.OpeningTxBroadcasted.ScriptOut,
		swap.StartingBlockHeight,
		policy.PaymentWindow,
		wantScript,
	)
	log.Debugf("Await confirmation for tx with id: %s on swap %s", swap.OpeningTxBroadcasted.TxId, swap.GetId().String())
	return NoOp
}

// recoverClaimPayment returns handled=false only when the backend has established
// that no payment can settle. All other outcomes must retain the taker's key.
func recoverClaimPayment(services *SwapServices, swap *SwapData) (event EventType, handled bool) {
	if swap.ClaimPreimage != "" {
		return Event_ActionSucceeded, true
	}
	preimage, err := services.lightning.RecoverClaimPayment(swap.OpeningTxBroadcasted.Payreq)
	if errors.Is(err, ErrClaimPaymentNotFound) || errors.Is(err, ErrClaimPaymentFailed) {
		return NoOp, false
	}
	if err == nil && preimage != "" {
		swap.ClaimPreimage = preimage
		return Event_ActionSucceeded, true
	}
	if err == nil {
		err = errors.New("payment recovery returned an empty preimage")
	}
	swap.LastErr = fmt.Errorf("claim payment outcome is unresolved: %w", err)
	log.Infof("[Swap:%s] %v; retaining taker key", swap.GetId(), swap.LastErr)
	// Keep checking even across long RPC outages. The ordinary FSM retry
	// budget is finite and would otherwise strand an accepted payment.
	if swap.toCancel != nil {
		swap.toCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	swap.toCancel = cancel
	services.toService.addNewTimeOut(ctx, 10*time.Second, swap.GetId().String())
	return NoOp, true
}

// ValidateTxAndPayClaimInvoiceAction pays the claim invoice
type ValidateTxAndPayClaimInvoiceAction struct{}

func (p *ValidateTxAndPayClaimInvoiceAction) Execute(services *SwapServices, swap *SwapData) EventType {
	lc := services.lightning
	onchain, _, validator, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		return swap.HandleError(err)
	}
	policy, err := swap.getTimelockPolicy()
	if err != nil {
		return swap.HandleError(err)
	}

	// todo get opening tx hex
	ok, err := validator.ValidateTx(swap.GetOpeningParams(), swap.OpeningTxHex)
	if err != nil {
		return swap.HandleError(err)
	}
	if !ok {
		return swap.HandleError(errors.New("tx is not valid"))
	}
	if event, recovered := recoverClaimPayment(services, swap); recovered {
		return event
	}
	if !policy.AllowNewClaimPayment {
		return swap.HandleError(errors.New("claim payments are disabled for legacy swaps"))
	}
	// Revalidate on recovery as well as before the confirmation watch.
	paymentHash, amountMsat, finalCLTVDelta, err := lc.DecodePayreq(swap.OpeningTxBroadcasted.Payreq)
	if err != nil {
		return swap.HandleError(err)
	}
	if swap.ClaimPaymentHash == "" || paymentHash != swap.ClaimPaymentHash {
		return swap.HandleError(errors.New("claim invoice payment hash does not match the validated invoice"))
	}
	if err := validateClaimInvoice(amountMsat, finalCLTVDelta, swap.GetClaimAmount(), policy); err != nil {
		return swap.HandleError(err)
	}

	var retryTime time.Duration = 120 * time.Second
	var interval time.Duration = 10 * time.Second

	if isdev.FastTests() {
		// Retry time should be in [s].
		if prtStr := os.Getenv("PAYMENT_RETRY_TIME"); prtStr != "" {
			prtInt, err := strconv.Atoi(prtStr)
			if err != nil {
				log.Debugf("could not read from PAYMENT_RETRY_TIME")
			} else {
				retryTime = time.Duration(prtInt) * time.Second
			}
		}
		interval = 1 * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), retryTime)
	defer cancel()

	var preimage string
	var payErr error
	for {
		select {
		case <-ctx.Done():
			return swap.HandleError(fmt.Errorf("could not pay invoice: timeout, last err: %v", payErr))
		case <-ticker.C:
			now, err := onchain.GetBlockHeight()
			if err != nil {
				return swap.HandleError(err)
			}
			if err := checkPaymentWindow(swap, now, policy); err != nil {
				return swap.HandleError(err)
			}

			preimage, err = lc.RebalancePayment(
				swap.OpeningTxBroadcasted.Payreq,
				swap.GetScid(),
				policy.MaxTotalCLTVDelta,
			)
			if err != nil {
				log.Infof("error trying to pay invoice: %v, retry...", err)
				payErr = err
				if event, recovered := recoverClaimPayment(services, swap); recovered {
					return event
				}
				// Only retry after proving the previous payment cannot settle.
				continue
			}

			swap.ClaimPreimage = preimage
			return Event_ActionSucceeded
		}
	}
}

// SetStartingBlockHeightAction checks the persisted payment anchor.
type SetStartingBlockHeightAction struct{}

// Execute preserves trusted anchors and rejects late or unanchored payments.
func (s *SetStartingBlockHeightAction) Execute(services *SwapServices, swap *SwapData) EventType {
	onchain, _, validator, err := services.getOnChainServices(swap.GetChain())
	if err != nil {
		swap.LastErr = err
		return Event_ActionFailed
	}

	now, err := onchain.GetBlockHeight()
	if err != nil {
		swap.LastErr = err
		return Event_ActionFailed
	}

	// Bitcoin and Liquid v7 anchor before exposing the taker key. Old Bitcoin
	// records lack this guarantee and must not initiate a new claim payment.
	if swap.GetChain() == btc_chain || swap.GetProtocolVersion() == PEERSWAP_PROTOCOL_VERSION {
		policy, err := swap.getTimelockPolicy()
		if err != nil {
			swap.LastErr = err
			return Event_ActionFailed
		}
		if err := checkPaymentWindow(swap, now, policy); err != nil {
			swap.LastErr = err
			swap.CancelMessage = err.Error()
			return Event_ActionFailed
		}
		return NoOp
	}

	// Preserve legacy Liquid refund recovery behavior.
	if swap.StartingBlockHeight == 0 {
		swap.StartingBlockHeight = now
	} else if now >= swap.StartingBlockHeight+(validator.GetCSVHeight()/2) {
		swap.LastErr = fmt.Errorf("too close to csv")
		swap.CancelMessage = swap.LastErr.Error()
		return Event_ActionFailed
	}

	return NoOp
}

type NoOpAction struct{}

func (n *NoOpAction) Execute(services *SwapServices, swap *SwapData) EventType {
	return NoOp
}

type NoOpDoneAction struct{}

func (a *NoOpDoneAction) Execute(services *SwapServices, swap *SwapData) EventType {
	// Remove possible message sender
	services.messengerManager.RemoveSender(swap.GetId().String())

	return Event_Done
}

type CancelAction struct{}

func (c *CancelAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if swap.LastErr != nil {
		swap.LastErrString = swap.LastErr.Error()
	}

	return Event_Done
}

type AddSuspiciousPeerAction struct {
	next Action
}

func (c *AddSuspiciousPeerAction) Execute(services *SwapServices, swap *SwapData) EventType {
	if err := services.policy.AddToSuspiciousPeerList(swap.PeerNodeId); err != nil {
		// Since retries are unlikely to succeed,log output and move to the next state.
		log.Infof("error adding peer %s to suspicious peer list: %v", swap.PeerNodeId, err)
		return c.next.Execute(services, swap)
	}
	log.Infof("added peer %s to suspicious peer list", swap.PeerNodeId)
	return c.next.Execute(services, swap)
}
