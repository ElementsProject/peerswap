package swap

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var errNodeDown = errors.New("node down")

// snapshotStore keeps what would be on disk.
type snapshotStore struct {
	*dummyStore
	last []byte
}

func (s *snapshotStore) UpdateData(fsm *SwapStateMachine) (err error) {
	s.last, err = json.Marshal(fsm)
	return err
}

// openingWallet records calls and lets the test decide the broadcast result.
type openingWallet struct {
	*dummyChain
	created     int
	broadcasts  []string
	heightErr   error
	onBroadcast func() error
}

func (w *openingWallet) GetBlockHeight() (uint32, error) { return 100, w.heightErr }

func (w *openingWallet) CreateOpeningTransaction(
	p *OpeningParams,
) (txHex, address, txID string, fee uint64, vout uint32, err error) {
	w.created++
	return w.dummyChain.CreateOpeningTransaction(p)
}

func (w *openingWallet) BroadcastOpeningTransaction(
	_ *OpeningParams,
	txID, txHex string,
	height uint32,
) (finalTxID, finalTxHex string, err error) {
	if height != 100 {
		return "", "", fmt.Errorf("unexpected height %d", height)
	}
	w.broadcasts = append(w.broadcasts, txID)
	if w.onBroadcast != nil {
		if err := w.onBroadcast(); err != nil {
			return "", "", err
		}
	}
	return "final-" + txID, "signed-" + txHex, nil
}

type openingFixture struct {
	services *SwapServices
	store    *snapshotStore
	wallet   *openingWallet
	fsm      *SwapStateMachine
	peer     string
}

func newOpeningFixture(t *testing.T) *openingFixture {
	t.Helper()
	services := getSwapServices(t, nil)
	f := &openingFixture{services: services, peer: "peer"}
	f.store = &snapshotStore{dummyStore: &dummyStore{}}
	chain, ok := services.bitcoinWallet.(*dummyChain)
	if !ok {
		t.Fatal("missing test wallet")
	}
	f.wallet = &openingWallet{dummyChain: chain}
	services.swapStore = f.store
	services.bitcoinWallet, services.bitcoinTxWatcher = f.wallet, f.wallet

	_, _, pubkey, _, scid := getTestParams()
	f.fsm = newSwapInSenderFSM(services, "self", f.peer)
	_, err := f.fsm.SendEvent(Event_SwapInSender_OnSwapInRequested, &SwapInRequestMessage{
		SwapId: f.fsm.SwapId, Amount: 100_000, Scid: scid, Network: suspensionBitcoinNetwork,
		Pubkey: pubkey, ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
	})
	assertNoError(t, err)
	return f
}

func (f *openingFixture) agree(t *testing.T) {
	t.Helper()
	_, _, pubkey, _, _ := getTestParams()
	_, err := f.fsm.SendEvent(
		Event_SwapInSender_OnAgreementReceived,
		&SwapInAgreementMessage{SwapId: f.fsm.SwapId, Pubkey: pubkey},
	)
	assertNoError(t, err)
}

func TestOpeningTxIsNotCreatedWithoutBlockHeight(t *testing.T) {
	f := newOpeningFixture(t)
	f.wallet.heightErr = errNodeDown
	f.agree(t)
	assertEqual(t, State_SwapCanceled, f.fsm.Current)
	if f.wallet.created != 0 {
		t.Fatalf("expected zero, got %v", f.wallet.created)
	}
	if got := len(f.wallet.broadcasts); got != 0 {
		t.Fatalf("len(f.wallet.broadcasts) = %d, want %d", got, 0)
	}
}

func TestSwapIsStoredBeforeOpeningTxIsBroadcast(t *testing.T) {
	f := newOpeningFixture(t)
	var stored SwapStateMachine
	f.wallet.onBroadcast = func() error { return json.Unmarshal(f.store.last, &stored) }
	f.agree(t)

	// Everything that is needed for the refund must be on disk.
	if stored.Data == nil {
		t.Fatal("missing stored.Data")
	}
	if stored.Data.OpeningTxBroadcasted == nil {
		t.Fatal("missing stored.Data.OpeningTxBroadcasted")
	}
	assertEqual(t, f.wallet.broadcasts[0], stored.Data.OpeningTxBroadcasted.TxId)
	assertEqual(t, "txhex", stored.Data.OpeningTxHex)
	assertEqual(t, f.fsm.Data.ClaimPreimage, stored.Data.ClaimPreimage)
	assertEqual(t, uint32(100), stored.Data.StartingBlockHeight)

	// The peer gets the final id, signing may have changed it.
	assertEqual(t, State_SwapInSender_AwaitClaimPayment, f.fsm.Current)
	assertEqual(t, "signed-txhex", f.fsm.Data.OpeningTxHex)
	if !strings.Contains(string(f.fsm.Data.NextMessage), "final-"+f.wallet.broadcasts[0]) {
		t.Fatal("opening message does not contain the final transaction ID")
	}
}

func TestCrashDuringBroadcastResumesSameOpeningTx(t *testing.T) {
	f := newOpeningFixture(t)
	var disk []byte
	f.wallet.onBroadcast = func() error { disk = f.store.last; return nil }
	f.agree(t)

	var stored SwapStateMachine
	assertNoError(t, json.Unmarshal(disk, &stored))
	stored.stateChange = newSwapInSenderFSM(f.services, "", "").stateChange
	recovered := swapInSenderFromStore(&stored, f.services)
	_, err := recovered.Recover()
	assertNoError(t, err)

	assertEqual(t, State_SwapInSender_AwaitClaimPayment, recovered.Current)
	assertEqual(t, 1, f.wallet.created)
	if got := len(f.wallet.broadcasts); got != 2 {
		t.Fatalf("len(f.wallet.broadcasts) = %d, want %d", got, 2)
	}
	assertEqual(t, f.wallet.broadcasts[0], f.wallet.broadcasts[1])
}

func TestUncertainBroadcastNeverCancels(t *testing.T) {
	f := newOpeningFixture(t)
	f.wallet.onBroadcast = func() error { return errNodeDown }
	f.agree(t)
	for range 15 {
		assertEqual(t, StateSwapInSenderPublishOpeningTx, f.fsm.Current)
		_, err := f.fsm.SendEvent(Event_OnTimeout, nil)
		assertNoError(t, err)
	}
	// A cancellation of the peer must not finish the swap either.
	_, err := f.fsm.SendEvent(Event_OnCancelReceived, &CancelMessage{SwapId: f.fsm.SwapId})
	if !errors.Is(err, ErrEventRejected) {
		t.Fatalf("got %v, want %v", err, ErrEventRejected)
	}
	assertEqual(t, StateSwapInSenderPublishOpeningTx, f.fsm.Current)

	f.wallet.onBroadcast = nil
	_, err = f.fsm.SendEvent(Event_OnTimeout, nil)
	assertNoError(t, err)
	assertEqual(t, State_SwapInSender_AwaitClaimPayment, f.fsm.Current)
	assertEqual(t, 1, f.wallet.created)
}

func TestOpeningRejectionAfterUncertainDeliveryKeepsRefundData(t *testing.T) {
	f := newOpeningFixture(t)
	f.wallet.onBroadcast = func() error { return errNodeDown }
	f.agree(t)
	f.wallet.onBroadcast = func() error { return ErrOpeningTxRejected }
	for range 6 {
		done, err := f.fsm.SendEvent(Event_OnTimeout, nil)
		assertNoError(t, err)
		assertEqual(t, false, done)
	}
	assertEqual(t, true, f.fsm.Data.OpeningTxPending)
	assertEqual(t, 1, f.wallet.created)
	assertEqual(t, StateSwapInSenderPublishOpeningTx, f.fsm.Current)
}

func TestMakersPublishStoredOpeningTx(t *testing.T) {
	for name, states := range map[string]States{
		"swap-in sender":    getSwapInSenderStates(),
		"swap-out receiver": getSwapOutReceiverStates(),
	} {
		create, publish := State_SwapInSender_BroadcastOpeningTx, StateSwapInSenderPublishOpeningTx
		if name == "swap-out receiver" {
			create, publish = State_SwapOutReceiver_BroadcastOpeningTx, StateSwapOutReceiverPublishOpeningTx
		}
		if publish != states[create].Events[Event_ActionSucceeded] {
			t.Fatalf("%s: unexpected transition to %s", name, states[create].Events[Event_ActionSucceeded])
		}
		if publish != states[publish].Events[Event_OnTimeout] {
			t.Fatalf("%s: unexpected transition to %s", name, states[publish].Events[Event_OnTimeout])
		}
		if _, ok := states[publish].Events[Event_OnCancelReceived]; ok {
			t.Fatalf("%s: must preserve pending opening after cancellation", name)
		}
		if states[publish].FailOnrecover {
			t.Fatalf("%s: expected resumable publication", name)
		}
	}
}
