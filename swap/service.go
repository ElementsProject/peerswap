package swap

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/elementsproject/peerswap/log"
	"github.com/elementsproject/peerswap/premium"

	"github.com/elementsproject/peerswap/messages"
)

const (
	//nolint:revive // Preserve the existing public protocol-version constant.
	PEERSWAP_PROTOCOL_VERSION = 7
)

var (
	AllowedAssets       = []string{"btc", "lbtc"}
	ErrSwapDoesNotExist = errors.New("swap does not exist")
	errMissingSwapID    = errors.New("missing swap ID in peer message")
)

type ErrMinimumSwapSize uint64

func (u ErrMinimumSwapSize) Error() string {
	return fmt.Sprintf("a minimum swap amount of %d msat is required", uint64(u))
}

type ErrUnknownSwapMessageType string

func (s ErrUnknownSwapMessageType) Error() string {
	return fmt.Sprintf("message type %s is unknown to peerswap", string(s))
}

type PeerNotAllowedError string

func (s PeerNotAllowedError) Error() string {
	return fmt.Sprintf("peer %s is not on allowlist", string(s))
}

type PeerIsSuspiciousError string

func (s PeerIsSuspiciousError) Error() string {
	return fmt.Sprintf("peer %s is on suspicious peer list", string(s))
}

func ErrReceivedMessageFromUnexpectedPeer(peerId string, swapId *SwapId) error {
	return fmt.Errorf("received a message from an unexpected peer, peerId: %s, swapId: %s", peerId, swapId.String())
}

// SwapService contains the logic for swaps
type SwapService struct {
	swapServices *SwapServices

	activeSwaps     map[string]*SwapStateMachine
	pendingRequests map[string]string
	pendingRecovery []*SwapStateMachine
	BitcoinEnabled  bool
	LiquidEnabled   bool
	sync.RWMutex

	lastMsgLog map[string]string
}

func NewSwapService(services *SwapServices) *SwapService {
	return &SwapService{
		swapServices:    services,
		activeSwaps:     map[string]*SwapStateMachine{},
		pendingRequests: make(map[string]string),
		LiquidEnabled:   services.liquidEnabled,
		BitcoinEnabled:  services.bitcoinEnabled,
		lastMsgLog:      map[string]string{},
	}
}

// Start adds callback to the messenger, txwatcher services and lightning client
func (s *SwapService) Start() error {
	// Account for saved swaps before any request handler can start a swap.
	// Actions still wait for RecoverSwaps after the version check.
	pending, err := s.ListActiveSwaps()
	if err != nil {
		return err
	}
	s.pendingRecovery = pending
	s.swapServices.toService = newTimeOutService(s.createTimeoutCallback)
	s.swapServices.messenger.AddMessageHandler(s.OnMessageReceived)

	if s.LiquidEnabled {
		s.swapServices.liquidTxWatcher.AddConfirmationCallback(s.OnTxConfirmed)
		s.swapServices.liquidTxWatcher.AddCsvCallback(s.OnCsvPassed)
	}
	if s.BitcoinEnabled {
		s.swapServices.bitcoinTxWatcher.AddConfirmationCallback(s.OnTxConfirmed)
		s.swapServices.bitcoinTxWatcher.AddCsvCallback(s.OnCsvPassed)
	}

	s.swapServices.lightning.AddPaymentCallback(s.OnPayment)

	return nil
}

func (s *SwapService) HasActiveSwaps() (bool, error) {
	swaps, err := s.swapServices.swapStore.ListAll()
	if err != nil {
		return false, err
	}
	for _, swap := range swaps {
		if !swap.IsFinished() {
			return true, nil
		}
	}
	return false, nil
}

// Register all saved IDs before resuming actions. Older databases may have
// multiple unfinished swaps on a channel. Each needs its own watcher.
func (s *SwapService) registerRecovery() ([]*SwapStateMachine, error) {
	s.Lock()
	defer s.Unlock()
	swaps := s.pendingRecovery
	if swaps == nil {
		var err error
		swaps, err = s.ListActiveSwaps()
		if err != nil {
			return nil, err
		}
	}
	var resume []*SwapStateMachine
	for _, swap := range swaps {
		id := swap.SwapId.String()
		if _, active := s.activeSwaps[id]; active {
			continue
		}
		s.restoreStateMachine(swap)
		s.activeSwaps[id] = swap
		resume = append(resume, swap)
	}
	s.pendingRecovery = nil
	return resume, nil
}

func (s *SwapService) restoreStateMachine(swap *SwapStateMachine) {
	switch {
	case swap.Type == SWAPTYPE_IN && swap.Role == SWAPROLE_SENDER:
		swapInSenderFromStore(swap, s.swapServices)
	case swap.Type == SWAPTYPE_IN && swap.Role == SWAPROLE_RECEIVER:
		swapInReceiverFromStore(swap, s.swapServices)
	case swap.Type == SWAPTYPE_OUT && swap.Role == SWAPROLE_SENDER:
		swapOutSenderFromStore(swap, s.swapServices)
	case swap.Type == SWAPTYPE_OUT && swap.Role == SWAPROLE_RECEIVER:
		swapOutReceiverFromStore(swap, s.swapServices)
	}
	swap.stateChange = sync.NewCond(&swap.stateMutex)
}

// RecoverSwaps tries to recover swaps that are not yet finished.
func (s *SwapService) RecoverSwaps() error {
	swaps, err := s.registerRecovery()
	if err != nil {
		return err
	}

	wg := &sync.WaitGroup{}
	for _, sw := range swaps {
		wg.Add(1)
		go func(swap *SwapStateMachine) {
			defer wg.Done()
			done, err := swap.Recover()
			if err != nil {
				log.Infof("[%s]: error recovering swap: %v", swap.SwapId.String(), err)
				return
			}

			if done {
				s.RemoveActiveSwap(swap.SwapId.String())
			}
		}(sw)
	}
	log.Debugf("Waiting for all pending swaps to recover.")
	wg.Wait()
	return nil
}

func (s *SwapService) logMsg(swapId, peerId, msgTypeString string, payload []byte) {
	s.Lock()
	defer s.Unlock()
	if lastMsgType, ok := s.lastMsgLog[swapId]; ok {
		if lastMsgType == msgTypeString {
			// We already logged this message, just tell that we received the
			// last message again.
			log.Debugf("[Messenger] From: %s got same message for swap: %s", peerId, swapId)
			return
		}
	}
	// We see the message type for this swap for the first time, we log the
	// message.
	s.lastMsgLog[swapId] = msgTypeString

	// The payload is omitted because it includes the blinding key.
	log.Debugf("[Messenger] From: %s got msgtype: %s for swap: %s", peerId, msgTypeString, swapId)
}

// OnMessageReceived handles incoming valid peermessages
func (s *SwapService) OnMessageReceived(peerId string, msgTypeString string, payload []byte) error {
	if len(payload) > 100*1024 {
		return errors.New("Payload is unexpectedly large")
	}
	msgType, err := messages.PeerswapCustomMessageType(msgTypeString)
	if err != nil {
		// Check for specific errors: even message type or message out of range
		// message type that peerswap is not interested in.
		if errors.Is(err, &messages.ErrNotPeerswapCustomMessage{}) {
			// These errors are expected and can be handled gracefully
			return nil
		}
		return err
	}
	switch msgType {
	default:
		// Do nothing here, as it will spam the cln log.
		return nil
	case messages.MESSAGETYPE_SWAPOUTREQUEST:
		var msg *SwapOutRequestMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		err = s.OnSwapOutRequestReceived(msg.SwapId, peerId, msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_SWAPOUTAGREEMENT:
		var msg *SwapOutAgreementMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		// Check if sender is expected swap partner peer.
		ok, err := s.isMessageSenderExpectedPeer(peerId, msg.SwapId)
		if err != nil {
			return err
		}
		if !ok {
			return ErrReceivedMessageFromUnexpectedPeer(peerId, msg.SwapId)
		}

		err = s.OnSwapOutAgreementReceived(msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_OPENINGTXBROADCASTED:
		var msg *OpeningTxBroadcastedMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		// Check if sender is expected swap partner peer.
		ok, err := s.isMessageSenderExpectedPeer(peerId, msg.SwapId)
		if err != nil {
			return err
		}
		if !ok {
			return ErrReceivedMessageFromUnexpectedPeer(peerId, msg.SwapId)
		}

		err = s.OnTxOpenedMessage(msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_CANCELED:
		var msg *CancelMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		// Check if sender is expected swap partner peer.
		ok, err := s.isMessageSenderExpectedPeer(peerId, msg.SwapId)
		if err != nil {
			return err
		}
		if !ok {
			return ErrReceivedMessageFromUnexpectedPeer(peerId, msg.SwapId)
		}

		err = s.OnCancelReceived(msg.SwapId, msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_SWAPINREQUEST:
		var msg *SwapInRequestMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		err = s.OnSwapInRequestReceived(msg.SwapId, peerId, msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_SWAPINAGREEMENT:
		var msg *SwapInAgreementMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		// Check if sender is expected swap partner peer.
		ok, err := s.isMessageSenderExpectedPeer(peerId, msg.SwapId)
		if err != nil {
			return err
		}
		if !ok {
			return ErrReceivedMessageFromUnexpectedPeer(peerId, msg.SwapId)
		}

		err = s.OnSwapInAgreementReceived(msg)
		if err != nil {
			return err
		}
	case messages.MESSAGETYPE_COOPCLOSE:
		var msg *CoopCloseMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg == nil || msg.SwapId == nil {
			return errMissingSwapID
		}
		s.logMsg(msg.SwapId.String(), peerId, msgTypeString, payload)
		// Check if sender is expected swap partner peer.
		ok, err := s.isMessageSenderExpectedPeer(peerId, msg.SwapId)
		if err != nil {
			return err
		}
		if !ok {
			return ErrReceivedMessageFromUnexpectedPeer(peerId, msg.SwapId)
		}

		err = s.OnCoopCloseReceived(msg.SwapId, msg)
		if err != nil {
			return err
		}
	}
	return nil
}

// OnTxConfirmed sends the txconfirmed event to the corresponding swap
func (s *SwapService) OnTxConfirmed(swapId string, txHex string, gotErr error) error {
	swap, err := s.GetActiveSwap(swapId)
	if err != nil {
		return err
	}

	event := Event_OnTxConfirmed
	if gotErr != nil {
		log.Infof("[%s]: got an error from the txwatcher, cancel swap: %v", swapId, gotErr)
		event = Event_ActionFailed
	}
	done, err := swap.SendEvent(event, &txConfirmationContext{txHex: txHex, err: gotErr})
	if err == ErrEventRejected {
		return nil
	} else if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// txConfirmationContext persists confirmation evidence under the FSM lock before
// any claim payment can start, including when a watcher races with a timeout.
type txConfirmationContext struct {
	txHex string
	err   error
}

func (c *txConfirmationContext) Validate(*SwapData) error { return nil }

func (c *txConfirmationContext) ApplyToSwapData(data *SwapData) error {
	if c.err != nil {
		data.LastErr = c.err
	} else {
		data.OpeningTxHex = c.txHex
	}
	return nil
}

// OnCsvPassed sends the csvpassed event to the corresponding swap
func (s *SwapService) OnCsvPassed(swapId string) error {
	swap, err := s.GetActiveSwap(swapId)
	if errors.Is(err, ErrSwapDoesNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	done, err := swap.SendEvent(Event_OnCsvPassed, nil)
	if err == ErrEventRejected {
		return nil
	} else if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// todo move wallet and chain / channel validation logic here
// SwapOut starts a new swap out process
func (s *SwapService) SwapOut(peer string, chain string, channelId string, initiator string, amtSat uint64, premiumLimitRatePpm int64) (*SwapStateMachine, error) {
	if chain == l_btc_chain {
		return nil, ErrNewLiquidSwapsDisabled
	}
	if !validSwapAmount(amtSat) {
		return nil, errSwapAmount
	}
	if !s.swapServices.policy.NewSwapsAllowed() {
		return nil, fmt.Errorf("swaps are disabled")
	}

	if s.swapServices.policy.IsPeerSuspicious(peer) {
		return nil, PeerIsSuspiciousError(peer)
	}

	if amtSat*1000 < s.swapServices.policy.GetMinSwapAmountMsat() {
		return nil, ErrMinimumSwapSize(s.swapServices.policy.GetMinSwapAmountMsat())
	}

	err := s.swapServices.lightning.CanSpend(amtSat * 1000)
	if err != nil {
		return nil, err
	}

	sp, err := s.swapServices.lightning.SpendableMsat(channelId)
	if err != nil {
		return nil, err
	}
	if sp < amtSat*1000 {
		return nil, fmt.Errorf("exceeding spendable amount_msat: %d", sp)
	}

	swap := newSwapOutSenderFSM(s.swapServices, initiator, peer)

	var bitcoinNetwork string
	var elementsAsset string
	if chain == l_btc_chain {
		elementsAsset = s.swapServices.liquidWallet.GetAsset()
	} else if chain == btc_chain {
		bitcoinNetwork = s.swapServices.bitcoinWallet.GetNetwork()
	} else {
		return nil, errors.New("invalid chain")
	}
	request := &SwapOutRequestMessage{
		ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
		SwapId:          swap.SwapId,
		Asset:           elementsAsset,
		Network:         bitcoinNetwork,
		Scid:            channelId,
		Amount:          amtSat,
		Pubkey:          hex.EncodeToString(swap.Data.GetPrivkey().PubKey().SerializeCompressed()),
		PremiumLimit:    premium.NewPPM(premiumLimitRatePpm).Compute(amtSat),
	}

	if err := s.startSwap(swap, Event_OnSwapOutStarted, request); err != nil {
		return nil, err
	}

	return swap, nil
}

// todo check prerequisites
// SwapIn starts a new swap in process
func (s *SwapService) SwapIn(peer string, chain string, channelId string, initiator string, amtSat uint64, premiumLimitRatePPM int64) (*SwapStateMachine, error) {
	if chain == l_btc_chain {
		return nil, ErrNewLiquidSwapsDisabled
	}
	if !validSwapAmount(amtSat) {
		return nil, errSwapAmount
	}
	if !s.swapServices.policy.NewSwapsAllowed() {
		return nil, fmt.Errorf("swaps are disabled")
	}

	if s.swapServices.policy.IsPeerSuspicious(peer) {
		return nil, PeerIsSuspiciousError(peer)
	}

	if amtSat*1000 < s.swapServices.policy.GetMinSwapAmountMsat() {
		return nil, ErrMinimumSwapSize(s.swapServices.policy.GetMinSwapAmountMsat())
	}

	err := s.swapServices.lightning.CanSpend(amtSat * 1000)
	if err != nil {
		return nil, err
	}
	rs, err := s.swapServices.lightning.ReceivableMsat(channelId)
	if err != nil {
		return nil, err
	}
	if rs < amtSat*1000 {
		return nil, fmt.Errorf("exceeding receivable amount_msat: %d", rs)
	}
	maximumSwapAmountSat, err := s.estimateMaximumSwapAmountSat(chain)
	if err != nil {
		return nil, err
	}
	if amtSat > maximumSwapAmountSat {
		return nil, fmt.Errorf("exceeding maximum swap amount: %d", maximumSwapAmountSat)
	}
	var bitcoinNetwork string
	var elementsAsset string
	if chain == l_btc_chain {
		elementsAsset = s.swapServices.liquidWallet.GetAsset()
	} else if chain == btc_chain {
		bitcoinNetwork = s.swapServices.bitcoinWallet.GetNetwork()
	} else {
		return nil, errors.New("invalid chain")
	}
	swap := newSwapInSenderFSM(s.swapServices, initiator, peer)

	request := &SwapInRequestMessage{
		ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
		SwapId:          swap.SwapId,
		Asset:           elementsAsset,
		Network:         bitcoinNetwork,
		Scid:            channelId,
		Amount:          amtSat,
		Pubkey:          hex.EncodeToString(swap.Data.GetPrivkey().PubKey().SerializeCompressed()),
		PremiumLimit:    premium.NewPPM(premiumLimitRatePPM).Compute(amtSat),
	}

	if err := s.startSwap(swap, Event_SwapInSender_OnSwapInRequested, request); err != nil {
		return nil, err
	}
	return swap, nil
}

// estimateMaximumSwapAmountSat estimates the maximum swap amount
// in satoshis for the specified chain.
// This retrieves the on-chain balance and opening tx fee from the wallet,
// and calculates the maximum amount available for swapping.
func (s *SwapService) estimateMaximumSwapAmountSat(chain string) (uint64, error) {
	if chain == l_btc_chain {
		liquidBalance, err := s.swapServices.liquidWallet.GetOnchainBalance()
		if err != nil {
			return 0, err
		}
		// estimatedFee is the amount (in satoshis) of the fee for the opening transaction.
		estimatedFee, err := s.swapServices.liquidWallet.GetFlatOpeningTXFee()
		if err != nil {
			return 0, err
		}
		// Calculate the available balance for swapping.
		return liquidBalance - estimatedFee, nil

	} else if chain == btc_chain {
		bitcoinBalance, err := s.swapServices.bitcoinWallet.GetOnchainBalance()
		if err != nil {
			return 0, err
		}
		// estimatedFee is the amount (in satoshis) of the fee for the opening transaction.
		estimatedFee, err := s.swapServices.bitcoinWallet.GetFlatOpeningTXFee()
		if err != nil {
			return 0, err
		}
		// Calculate the available balance for swapping.
		return bitcoinBalance - estimatedFee, nil
	}
	return 0, errors.New("invalid chain")
}

// OnSwapInRequestReceived creates a new swap-in process and sends the event to the swap statemachine
func (s *SwapService) OnSwapInRequestReceived(swapId *SwapId, peerId string, message *SwapInRequestMessage) error {
	if err := s.reserveRequest(swapId, peerId); err != nil {
		return err
	}
	defer s.releaseRequest(swapId.String())
	if message.Network == "" || message.Asset != "" {
		return s.rejectNewLiquidSwap(swapId, peerId)
	}
	var (
		premiumValue int64
		err          error
	)
	if !validSwapAmount(message.Amount) {
		return errSwapAmount
	}
	// Network is the desired on-chain network to use. This can be:
	// Bitcoin: mainnet, testnet, signet, regtest
	// Liquid: The field is left blank as the asset id also defines the bitcoinNetwork.
	if message.Network == "" {
		premiumValue, err = s.swapServices.ps.Compute(peerId, premium.LBTC, premium.SwapIn, message.Amount)
		if err != nil {
			return err
		}
	} else {
		premiumValue, err = s.swapServices.ps.Compute(peerId, premium.BTC, premium.SwapIn, message.Amount)
		if err != nil {
			return err
		}
	}

	if premiumValue > message.PremiumLimit {
		err := fmt.Errorf("unacceptable premium: %d, limit: %d", premiumValue, message.PremiumLimit)
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	err = s.swapServices.lightning.CanSpend(message.Amount * 1000)
	if err != nil {
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	sp, err := s.swapServices.lightning.SpendableMsat(message.Scid)
	if err != nil {
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	if sp < message.Amount*1000 {
		err = fmt.Errorf("exceeding spendable amount_msat: %d", sp)
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	success, failureReason, err := s.swapServices.lightning.ProbePayment(message.Scid, message.Amount*1000)
	if err != nil {
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}
	if !success {
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: "The prepayment probe was unsuccessful." + failureReason,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	swap := newSwapInReceiverFSM(swapId, s.swapServices, peerId)
	return s.startSwap(swap, Event_SwapInReceiver_OnRequestReceived, message)
}

// OnSwapOutRequestReceived creates a new swap-out process and sends the event to the swap statemachine
func (s *SwapService) OnSwapOutRequestReceived(swapId *SwapId, peerId string, message *SwapOutRequestMessage) error {
	if err := s.reserveRequest(swapId, peerId); err != nil {
		return err
	}
	defer s.releaseRequest(swapId.String())
	if message.Network == "" || message.Asset != "" {
		return s.rejectNewLiquidSwap(swapId, peerId)
	}
	var (
		premiumValue int64
		err          error
	)
	if !validSwapAmount(message.Amount) {
		return errSwapAmount
	}
	// Network is the desired on-chain network to use. This can be:
	// Bitcoin: mainnet, testnet, signet, regtest
	// Liquid: The field is left blank as the asset id also defines the bitcoinNetwork.
	if message.Network == "" {
		premiumValue, err = s.swapServices.ps.Compute(peerId, premium.LBTC, premium.SwapOut, message.Amount)
		if err != nil {
			return err
		}
	} else {
		premiumValue, err = s.swapServices.ps.Compute(peerId, premium.BTC, premium.SwapOut, message.Amount)
		if err != nil {
			return err
		}
	}
	if premiumValue > message.PremiumLimit {
		err := fmt.Errorf("unacceptable premium: %d, limit: %d", premiumValue, message.PremiumLimit)
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}
	rs, err := s.swapServices.lightning.ReceivableMsat(message.Scid)
	if err != nil {
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	if rs < message.Amount*1000 {
		err = fmt.Errorf("exceeding receivable amount_msat: %d", rs)
		msg := fmt.Sprintf("from the %s peer: %s", s.swapServices.lightning.Implementation(), err.Error())
		// We want to tell our peer why we can not do this swap.
		msgBytes, msgType, err := MarshalPeerswapMessage(&CancelMessage{
			SwapId:  swapId,
			Message: msg,
		})
		s.swapServices.messenger.SendMessage(peerId, msgBytes, msgType)
		return err
	}

	swap := newSwapOutReceiverFSM(swapId, s.swapServices, peerId)
	return s.startSwap(swap, Event_OnSwapOutRequestReceived, message)
}

// OnSwapInAgreementReceived sends the agreementreceived event to the corresponding swap state machine
func (s *SwapService) OnSwapInAgreementReceived(msg *SwapInAgreementMessage) error {
	swap, err := s.GetActiveSwap(msg.SwapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_SwapInSender_OnAgreementReceived, msg)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// OnSwapOutAgreementReceived sends the FeeInvoiceReceived event to the corresponding swap state machine
func (s *SwapService) OnSwapOutAgreementReceived(message *SwapOutAgreementMessage) error {
	swap, err := s.GetActiveSwap(message.SwapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnFeeInvoiceReceived, message)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// OnFeeInvoiceNotification sends the FeeInvoicePaid event to the corresponding swap state machine
func (s *SwapService) OnFeeInvoiceNotification(swapId *SwapId) error {
	swap, err := s.GetActiveSwap(swapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnFeeInvoicePaid, nil)
	if err != nil {
		return err
	}

	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// OnClaimInvoiceNotification sends the ClaimInvoicePaid event to the corresponding swap state machine
func (s *SwapService) OnClaimInvoiceNotification(swapId *SwapId) error {
	swap, err := s.GetActiveSwap(swapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnClaimInvoicePaid, nil)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// OnTxOpenedMessage sends the TxOpenedMessage event to the corresponding swap state machine
func (s *SwapService) OnTxOpenedMessage(message *OpeningTxBroadcastedMessage) error {
	swap, err := s.GetActiveSwap(message.SwapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnTxOpenedMessage, message)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// SenderOnTxConfirmed sends the TxConfirmed event to the corresponding swap state machine
func (s *SwapService) SenderOnTxConfirmed(swapId string) error {
	swap, err := s.GetActiveSwap(swapId)
	if err != nil {
		return err
	}
	done, err := swap.SendEvent(Event_OnTxConfirmed, nil)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	s.RemoveActiveSwap(swap.SwapId.String())
	return nil
}

// OnPayment handles incoming payments and if it corresponds to a claim or
// fee invoice passes the dater to the corresponding function
func (s *SwapService) OnPayment(swapIdStr string, invoiceType InvoiceType) {
	swapId, err := ParseSwapIdFromString(swapIdStr)
	if err != nil {
		log.Infof("parse swapId error")
		return
	}

	// Check for claim_ label
	switch invoiceType {
	case INVOICE_FEE:
		if err := s.OnFeeInvoiceNotification(swapId); err != nil {
			log.Infof("[SwapService] Error OnFeeInvoiceNotification: %v", err)
			return
		}
	case INVOICE_CLAIM:
		if err := s.OnClaimInvoiceNotification(swapId); err != nil {
			log.Infof("[SwapService] Error OnClaimInvoiceNotification: %v", err)
			return
		}
	default:
		return
	}
}

// OnCancelReceived sends the CancelReceived event to the corresponding swap state machine
func (s *SwapService) OnCancelReceived(swapId *SwapId, cancelMsg *CancelMessage) error {
	swap, err := s.GetActiveSwap(swapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnCancelReceived, cancelMsg)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// OnCoopCloseReceived sends the CoopMessage event to the corresponding swap state machine
func (s *SwapService) OnCoopCloseReceived(swapId *SwapId, coopCloseMessage *CoopCloseMessage) error {
	swap, err := s.GetActiveSwap(swapId.String())
	if err != nil {
		return err
	}

	done, err := swap.SendEvent(Event_OnCoopCloseReceived, coopCloseMessage)
	if err != nil {
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// ListSwaps returns all swaps stored
func (s *SwapService) ListSwaps() ([]*SwapStateMachine, error) {
	return s.swapServices.swapStore.ListAll()
}

// ListSwapsByPeer only returns the swaps that are done with a specific peer
func (s *SwapService) ListSwapsByPeer(peer string) ([]*SwapStateMachine, error) {
	return s.swapServices.swapStore.ListAllByPeer(peer)
}

func (s *SwapService) GetSwap(swapId string) (*SwapStateMachine, error) {
	return s.swapServices.swapStore.GetData(swapId)
}

func (s *SwapService) ResendLastMessage(swapId string) error {
	swap, err := s.GetActiveSwap(swapId)
	if err != nil {
		return err
	}
	action := &SendMessageAction{}
	event := action.Execute(s.swapServices, swap.Data)
	if event == Event_ActionFailed {
		return swap.Data.LastErr
	}
	return nil
}

func (s *SwapService) ListActiveSwaps() ([]*SwapStateMachine, error) {
	swaps, err := s.swapServices.swapStore.ListAll()
	if err != nil {
		return nil, err
	}

	activeSwaps := []*SwapStateMachine{}

	for _, swap := range swaps {
		if swap.IsFinished() {
			continue
		}
		activeSwaps = append(activeSwaps, swap)
	}
	return activeSwaps, nil
}

// GetActiveSwap returns the active swap, or an error if it does not exist
func (s *SwapService) GetActiveSwap(swapId string) (*SwapStateMachine, error) {
	s.RLock()
	defer s.RUnlock()
	if swap, ok := s.activeSwaps[swapId]; ok {
		return swap, nil
	}
	return nil, ErrSwapDoesNotExist
}

// RemoveActiveSwap removes a swap from the active swap map
func (s *SwapService) RemoveActiveSwap(swapId string) {
	s.Lock()
	defer s.Unlock()
	delete(s.lastMsgLog, swapId)
	delete(s.activeSwaps, swapId)
}

// Suppress retransmissions before the request can trigger a probe, generate
// a key or send a cancellation. A saved swap may still be awaiting recovery.
func (s *SwapService) reserveRequest(id *SwapId, peer string) error {
	if id == nil {
		return errors.New("missing swap id")
	}
	key := id.String()
	duplicate := func(owner string) error {
		if owner != peer {
			return ErrReceivedMessageFromUnexpectedPeer(peer, id)
		}
		return AlreadyExistsError
	}
	s.Lock()
	defer s.Unlock()
	if active, ok := s.activeSwaps[key]; ok {
		return duplicate(active.Data.PeerNodeId)
	}
	if owner, ok := s.pendingRequests[key]; ok {
		return duplicate(owner)
	}
	saved, err := s.swapServices.swapStore.GetData(key)
	if err == nil {
		if saved.Data == nil {
			return ErrAlreadyExists
		}
		return duplicate(saved.Data.PeerNodeId)
	}
	if !errors.Is(err, ErrDataNotAvailable) {
		return err
	}
	s.pendingRequests[key] = peer
	return nil
}

func (s *SwapService) releaseRequest(id string) {
	s.Lock()
	defer s.Unlock()
	delete(s.pendingRequests, id)
}

func (s *SwapService) startSwap(swap *SwapStateMachine, event EventType, request EventContext) error {
	swap.mutex.Lock()
	defer swap.mutex.Unlock()
	done, err := swap.sendEventLocked(event, request, s.createSwap)
	if err != nil {
		// A different swap occupying the channel is a normal rejection.
		// A duplicate ID must never cancel the original swap.
		var busy ActiveSwapError
		if swap.Role == SWAPROLE_RECEIVER && errors.As(err, &busy) {
			payload, kind, encodeErr := MarshalPeerswapMessage(&CancelMessage{
				SwapId: swap.SwapId, Message: busy.Error(),
			})
			if encodeErr != nil {
				return encodeErr
			}
			if sendErr := s.swapServices.messenger.SendMessage(swap.Data.PeerNodeId, payload, kind); sendErr != nil {
				return errors.Join(err, sendErr)
			}
		}
		return err
	}
	if done {
		s.RemoveActiveSwap(swap.SwapId.String())
	}
	return nil
}

// Publish the fully initialized swap to callbacks only after the first
// write succeeds. Recovery attaches an existing record through registerRecovery.
func (s *SwapService) createSwap(swap *SwapStateMachine) error {
	s.Lock()
	defer s.Unlock()
	id := swap.SwapId.String()
	if err := s.checkSwapLocked(id, swap.Data.GetScid()); err != nil {
		return err
	}
	if err := s.swapServices.swapStore.Create(swap); err != nil {
		return err
	}
	s.activeSwaps[id] = swap
	return nil
}

func (s *SwapService) checkSwapLocked(swapID, channelID string) error {
	if _, ok := s.activeSwaps[swapID]; ok {
		return AlreadyExistsError
	}
	scid := strings.ReplaceAll(channelID, ":", "x")
	for _, swap := range s.pendingRecovery {
		if swap.SwapId.String() == swapID {
			return AlreadyExistsError
		}
		if swap.Data.GetScidInBoltFormat() == scid {
			return ActiveSwapError{channelId: channelID, swapId: swap.SwapId.String()}
		}
	}
	for id, swap := range s.activeSwaps {
		if swap.Data.GetScidInBoltFormat() == scid {
			return ActiveSwapError{channelId: channelID, swapId: id}
		}
	}
	return nil
}

type ActiveSwapError struct {
	channelId string
	swapId    string
}

func (e ActiveSwapError) Error() string {
	return fmt.Sprintf("already has an active swap on channel %s: %s", e.channelId, e.swapId)
}

type WrongAssetError string

func (e WrongAssetError) Error() string {
	return fmt.Sprintf("unallowed asset: %s", string(e))
}

// isMessageSenderExpectedPeer returns true if the senderId matches the
// PeerNodeId of the swap, false if not.
func (s *SwapService) isMessageSenderExpectedPeer(senderId string, swapId *SwapId) (bool, error) {
	swap, err := s.GetActiveSwap(swapId.String())
	if err != nil {
		return false, err
	}
	return swap.Data.PeerNodeId == senderId, nil
}

func (s *SwapService) createTimeoutCallback(swapId string) func() {
	return func() {
		swap, err := s.GetActiveSwap(swapId)
		if err == ErrSwapDoesNotExist {
			return
		}
		if err != nil {
			log.Debugf("[SwapService] timeout callback: %v", err)
			return
		}

		done, err := swap.SendEvent(Event_OnTimeout, nil)
		if err == ErrEventRejected {
			return
		}
		if err != nil {
			log.Debugf("[SwapService] SendEvent(): %v", err)
			return
		}

		if done {
			s.RemoveActiveSwap(swap.SwapId.String())
		}
	}
}
