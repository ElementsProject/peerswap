package swap

import (
	"errors"
	"fmt"
	"time"

	"github.com/elementsproject/peerswap/labels"
	"github.com/elementsproject/peerswap/log"
)

const (
	transactionRetryInterval = 30 * time.Second
	// Follow the same depth thresholds as BitcoinMinConfs and LiquidConfs.
	bitcoinClaimDepth = 3
	liquidClaimDepth  = 2
)

// The FSM checkpoints the signed transaction before entering the
// confirmation state, including when replaying an action during recovery.
func prepareClaim(services *SwapServices, data *SwapData,
	sign func(Wallet) (txID, txHex, address string, err error),
) error {
	if data.ClaimTxId != "" {
		// Older records may contain only an ID. Never sign a competing claim.
		return nil
	}
	watcher, wallet, _, err := services.getOnChainServices(data.GetChain())
	if err != nil {
		return err
	}
	height, err := watcher.GetBlockHeight()
	if err != nil {
		// Do not delay a time-sensitive claim if only the tip is unavailable.
		height = data.StartingBlockHeight
	}
	txID, txHex, address, err := sign(wallet)
	if err != nil {
		return err
	}
	if txID == "" || txHex == "" {
		return errors.New("wallet returned an incomplete signed claim")
	}
	data.ClaimTxId, data.ClaimTxHex, data.ClaimAddress = txID, txHex, address
	data.ClaimStartHeight = height
	return nil
}

// Reuse normal recovery and timeouts so that operators still see the
// swap in the active list until the local claim or refund confirms.
func awaitClaimConfirmation(pending, confirmed StateType) State {
	return State{
		Action: &confirmClaim{confirmed: confirmed},
		Events: Events{Event_OnTimeout: pending, Event_ActionSucceeded: confirmed},
	}
}

type confirmClaim struct {
	confirmed StateType
}

func (a *confirmClaim) Execute(services *SwapServices, data *SwapData) EventType {
	done, err := a.check(services, data)
	if err != nil {
		log.Infof("[Swap:%s] claim %s still pending: %v", data.GetId().Short(), data.ClaimTxId, err)
	}
	if done {
		if data.toCancel != nil {
			data.toCancel()
		}
		return Event_ActionSucceeded
	}
	scheduleTransactionRetry(services, data)
	return NoOp
}

func (a *confirmClaim) check(services *SwapServices, data *SwapData) (bool, error) {
	chain := data.GetChain()
	watcher, wallet, validator, err := services.getOnChainServices(chain)
	if err != nil {
		return false, err
	}
	if data.ClaimTxId == "" {
		return false, errors.New("missing claim transaction ID")
	}
	height, heightErr := watcher.GetBlockHeight()
	claim := data.claimForConfirmation(height)
	confs, lookupErr := claimDepth(wallet, claim, heightErr)
	if lookupErr != nil {
		// A tip or lookup error must not prevent first publication.
		if data.claimBroadcast {
			return false, lookupErr
		}
		log.Infof("Unable to check claim %s: %v", claim.TxID, lookupErr)
	} else if confs > 0 {
		if chain == l_btc_chain {
			return confs >= liquidClaimDepth, nil
		}
		return confs >= bitcoinClaimDepth, nil
	}
	if data.claimBroadcast && data.lastClaimBroadcast == height {
		return false, nil
	}
	return false, a.broadcast(data, wallet, validator, claim)
}

func (data *SwapData) claimForConfirmation(height uint32) *ClaimTx {
	claim := &ClaimTx{
		TxID:           data.ClaimTxId,
		OpeningTxID:    data.GetOpeningTxId(),
		OpeningTxHex:   data.OpeningTxHex,
		OpeningVout:    data.GetOpeningVout(),
		StartingHeight: data.ClaimStartHeight,
		Height:         height,
	}
	if claim.StartingHeight == 0 {
		claim.StartingHeight = data.StartingBlockHeight
	}
	return claim
}

func claimDepth(wallet Wallet, claim *ClaimTx, heightErr error) (uint32, error) {
	if heightErr != nil {
		return 0, heightErr
	}
	return wallet.GetClaimConfirmations(claim)
}

func (a *confirmClaim) broadcast(data *SwapData, wallet Wallet, validator Validator, claim *ClaimTx) error {
	if data.ClaimTxHex == "" {
		// Recover an in-flight ID-only record from an older wallet. A miss
		// is inconclusive, so keep checking without creating another spend.
		raw, err := wallet.GetClaimTxHex(claim)
		if err != nil {
			return err
		}
		if raw == "" {
			return errors.New("wallet does not have the saved claim yet")
		}
		id, err := validator.TxIdFromHex(raw)
		if err != nil || id != claim.TxID {
			return fmt.Errorf("wallet transaction does not match claim %s", claim.TxID)
		}
		data.ClaimTxHex = raw
	}
	if err := wallet.PublishRawTransaction(data.ClaimTxHex); err != nil {
		return err
	}
	data.claimBroadcast = true
	data.lastClaimBroadcast = claim.Height
	if data.ClaimAddress != "" {
		a.labelClaim(wallet, data)
	}
	return nil
}

func (a *confirmClaim) labelClaim(wallet Wallet, data *SwapData) {
	label := labels.ClaimByInvoice
	switch a.confirmed {
	case State_ClaimedCsv:
		label = labels.ClaimByCsv
	case State_ClaimedCoop:
		label = labels.ClaimByCoop
	}
	if err := wallet.SetLabel(data.ClaimTxId, data.ClaimAddress, label(data.GetId().Short())); err != nil {
		log.Infof("Error labeling claim %s: %v", data.ClaimTxId, err)
	} else {
		data.ClaimAddress = ""
	}
}
