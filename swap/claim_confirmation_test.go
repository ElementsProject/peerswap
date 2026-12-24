package swap

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.etcd.io/bbolt"
)

const (
	testClaimID     = "claim"
	testSignedClaim = "signed"
)

type claimTestWallet struct {
	*dummyChain
	signs                       int
	sent                        []string
	height, confirmations       uint32
	heightErr                   error
	signErr, sendErr, lookupErr error
	beforeSend                  func()
	legacyHex                   string
}

func (w *claimTestWallet) GetBlockHeight() (uint32, error) { return w.height, w.heightErr }

func (w *claimTestWallet) GetClaimConfirmations(*ClaimTx) (uint32, error) {
	return w.confirmations, w.lookupErr
}

func (w *claimTestWallet) GetClaimTxHex(*ClaimTx) (string, error) {
	return w.legacyHex, nil
}

//nolint:revive // Match the Validator interface.
func (w *claimTestWallet) TxIdFromHex(raw string) (string, error) {
	if raw != testSignedClaim {
		return "unrelated", nil
	}
	return testClaimID, nil
}

func (w *claimTestWallet) PublishRawTransaction(raw string) error {
	if w.beforeSend != nil {
		w.beforeSend()
	}
	w.sent = append(w.sent, raw)
	return w.sendErr
}

func (w *claimTestWallet) sign() (string, string, string, error) {
	w.signs++
	return testClaimID, testSignedClaim, "address", w.signErr
}

func (w *claimTestWallet) CreatePreimageSpendingTransaction(
	*OpeningParams,
	*ClaimParams,
) (string, string, string, error) {
	return w.sign()
}

func (w *claimTestWallet) CreateCsvSpendingTransaction(*OpeningParams, *ClaimParams) (string, string, string, error) {
	return w.sign()
}

func (w *claimTestWallet) CreateCoopSpendingTransaction(
	*OpeningParams,
	*ClaimParams,
	Signer,
) (string, string, string, error) {
	return w.sign()
}

func newPendingClaim(
	t *testing.T,
	chain string,
	state StateType,
) (*SwapStateMachine, *claimTestWallet, *snapshotStore) {
	t.Helper()
	services := getSwapServices(t, nil)
	w := &claimTestWallet{dummyChain: services.bitcoinWallet.(*dummyChain), height: 800010}
	services.bitcoinWallet, services.bitcoinTxWatcher, services.bitcoinValidator = w, w, w
	services.liquidWallet, services.liquidTxWatcher, services.liquidValidator = w, w, w
	store := &snapshotStore{dummyStore: &dummyStore{}}
	services.swapStore = store
	fsm := newSwapInSenderFSM(services, "self", "peer")
	if state == State_SwapInReceiver_ClaimSwap {
		fsm = newSwapInReceiverFSM(fsm.SwapId, services, "peer")
	}
	d := swapDataForPolicy(chain, PEERSWAP_PROTOCOL_VERSION)
	d.SwapInRequest.SwapId, d.SwapInRequest.Amount = fsm.SwapId, 100000
	d.StartingBlockHeight = 800000
	d.OpeningTxBroadcasted = &OpeningTxBroadcastedMessage{TxId: "funding", ScriptOut: 1}
	d.CoopClose = &CoopCloseMessage{SwapId: fsm.SwapId, Privkey: strings.Repeat("01", 32)}
	fsm.Current, fsm.Data = state, d
	return fsm, w, store
}

func TestClaimRecoveryFromDurableSignature(t *testing.T) {
	for _, tc := range []struct {
		name, chain         string
		sign, waiting, done StateType
		depth               uint32
	}{
		{"preimage", btc_chain, State_SwapInReceiver_ClaimSwap, StateAwaitPreimageConfirmation, State_ClaimedPreimage, 3},
		{"refund", btc_chain, State_SwapInSender_ClaimSwapCsv, StateAwaitCsvConfirmation, State_ClaimedCsv, 3},
		{"cooperative", btc_chain, State_SwapInSender_ClaimSwapCoop, StateAwaitCoopConfirmation, State_ClaimedCoop, 3},
		{"liquid refund", l_btc_chain, State_SwapInSender_ClaimSwapCsv, StateAwaitCsvConfirmation, State_ClaimedCsv, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsm, wallet, db := newPendingClaim(t, tc.chain, tc.sign)
			var disk []byte
			wallet.beforeSend = func() { disk = db.last }
			wallet.sendErr = errors.New("reply lost")
			done, err := fsm.Recover()
			assertNoError(t, err)
			assertEqual(t, false, done)
			assertEqual(t, tc.waiting, fsm.Current)
			assertEqual(t, false, fsm.IsFinished())
			if got, want := wallet.sent, []string{testSignedClaim}; !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}

			// Restart from exactly what had reached the store before send.
			wallet.beforeSend, wallet.sendErr = nil, nil
			var recovered SwapStateMachine
			assertNoError(t, json.Unmarshal(disk, &recovered))
			assertEqual(t, testClaimID, recovered.Data.ClaimTxId)
			assertEqual(t, testSignedClaim, recovered.Data.ClaimTxHex)
			assertEqual(t, tc.sign, recovered.Current)
			recovered.States, recovered.swapServices = fsm.States, fsm.swapServices
			recovered.stateChange = sync.NewCond(&recovered.stateMutex)
			done, err = recovered.Recover()
			assertNoError(t, err)
			assertEqual(t, false, done)
			assertEqual(t, 1, wallet.signs)
			if got, want := wallet.sent, []string{testSignedClaim, testSignedClaim}; !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}

			tick := func(wantDone bool) {
				t.Helper()
				done, err := recovered.SendEvent(Event_OnTimeout, nil)
				assertNoError(t, err)
				assertEqual(t, wantDone, done)
			}
			tick(false)
			if got := len(wallet.sent); got != 2 {
				t.Fatalf("len(wallet.sent) = %d, want %d", got, 2)
			}
			wallet.height++
			tick(false)
			if got, want := wallet.sent, []string{testSignedClaim, testSignedClaim, testSignedClaim}; !slices.Equal(
				got,
				want,
			) {
				t.Fatalf("got %v, want %v", got, want)
			}
			wallet.confirmations = tc.depth - 1
			tick(false)
			wallet.confirmations = tc.depth
			tick(true)
			assertEqual(t, tc.done, recovered.Current)
			assertEqual(t, true, recovered.IsFinished())
			if got := len(wallet.sent); got != 3 {
				t.Fatalf("len(wallet.sent) = %d, want %d", got, 3)
			}
			assertEqual(t, 1, wallet.signs)
		})
	}
}

type failingCheckpoint struct{ *snapshotStore }

func (s *failingCheckpoint) UpdateData(fsm *SwapStateMachine) error {
	if fsm.Data.ClaimTxHex != "" || fsm.Data.OpeningTxPending {
		return errors.New("storage unavailable")
	}
	return s.snapshotStore.UpdateData(fsm)
}

func TestNoPublicationOnFailedCheckpoint(t *testing.T) {
	fsm, w, db := newPendingClaim(t, btc_chain, State_SwapInReceiver_ClaimSwap)
	fsm.swapServices.swapStore = &failingCheckpoint{db}
	_, err := fsm.Recover()
	if err == nil || !strings.Contains(err.Error(), "storage unavailable") {
		t.Fatalf("expected checkpoint failure, got %v", err)
	}
	if got := len(w.sent); got != 0 {
		t.Fatalf("len(w.sent) = %d, want %d", got, 0)
	}

	f := newOpeningFixture(t)
	f.services.swapStore = &failingCheckpoint{f.store}
	_, _, pubkey, _, _ := getTestParams()
	_, err = f.fsm.SendEvent(
		Event_SwapInSender_OnAgreementReceived,
		&SwapInAgreementMessage{SwapId: f.fsm.SwapId, Pubkey: pubkey},
	)
	if err == nil || !strings.Contains(err.Error(), "storage unavailable") {
		t.Fatalf("expected checkpoint failure, got %v", err)
	}
	if got := len(f.wallet.broadcasts); got != 0 {
		t.Fatalf("len(f.wallet.broadcasts) = %d, want %d", got, 0)
	}
}

func TestOldClaimNeverResigned(t *testing.T) {
	fsm, w, _ := newPendingClaim(t, btc_chain, State_SwapInReceiver_ClaimSwap)
	fsm.Data.ClaimTxId = testClaimID
	for _, raw := range []string{"", "another-wallet-transaction", testSignedClaim} {
		w.legacyHex = raw
		done, err := fsm.Recover()
		assertNoError(t, err)
		assertEqual(t, false, done)
	}
	if w.signs != 0 {
		t.Fatalf("expected zero, got %v", w.signs)
	}
	if got, want := w.sent, []string{testSignedClaim}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPendingClaimRetriesSigningAndLookup(t *testing.T) {
	fsm, w, _ := newPendingClaim(t, btc_chain, State_SwapInReceiver_ClaimSwap)
	w.signErr = errNodeDown
	done, err := fsm.Recover()
	assertNoError(t, err)
	assertEqual(t, false, done)
	if got := len(w.sent); got != 0 {
		t.Fatalf("len(w.sent) = %d, want %d", got, 0)
	}
	w.signErr, w.lookupErr = nil, errNodeDown
	done, err = fsm.SendEvent(Event_OnTimeout, nil)
	assertNoError(t, err)
	assertEqual(t, false, done)
	if got, want := w.sent, []string{testSignedClaim}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	w.lookupErr = nil
	w.confirmations = bitcoinClaimDepth
	done, err = fsm.SendEvent(Event_OnTimeout, nil)
	assertNoError(t, err)
	assertEqual(t, true, done)
}

func TestClaimBroadcastWithoutBlockHeight(t *testing.T) {
	fsm, w, _ := newPendingClaim(t, btc_chain, State_SwapInReceiver_ClaimSwap)
	w.height, w.heightErr = 0, errNodeDown
	w.sendErr = errNodeDown
	done, err := fsm.Recover()
	assertNoError(t, err)
	assertEqual(t, false, done)
	assertEqual(t, 1, len(w.sent))

	// Retry the failed send even with no tip. Once accepted, wait for
	// the watcher to recover before considering another broadcast.
	w.sendErr = nil
	for range 4 {
		done, err = fsm.SendEvent(Event_OnTimeout, nil)
		assertNoError(t, err)
		assertEqual(t, false, done)
		assertEqual(t, 2, len(w.sent))
	}

	w.height, w.heightErr = 800012, nil
	w.confirmations = bitcoinClaimDepth
	done, err = fsm.SendEvent(Event_OnTimeout, nil)
	assertNoError(t, err)
	assertEqual(t, true, done)
	assertEqual(t, 2, len(w.sent))
	assertEqual(t, 1, w.signs)
}

func TestLegacyOpeningAlreadyPublished(t *testing.T) {
	f := newOpeningFixture(t)
	f.agree(t)
	f.fsm.Current = State_SwapInSender_BroadcastOpeningTx
	f.fsm.Data.OpeningTxPending = false
	_, err := f.fsm.Recover()
	assertNoError(t, err)
	assertEqual(t, State_SwapInSender_AwaitClaimPayment, f.fsm.Current)
	assertEqual(t, 1, f.wallet.created)
	if got := len(f.wallet.broadcasts); got != 1 {
		t.Fatalf("len(f.wallet.broadcasts) = %d, want %d", got, 1)
	}
}

// Closing the database discards the in-memory FSM and any outstanding
// timers. Recovery must reconstruct the pending claim from the record alone.
func TestClaimSurvivesDatabaseReopen(t *testing.T) {
	fsm, wallet, _ := newPendingClaim(t, btc_chain, State_SwapInReceiver_ClaimSwap)
	fsm.Data.SwapInRequest.Scid = "1x2x3"
	path := filepath.Join(t.TempDir(), "swaps.db")
	open := func() *bbolt.DB {
		t.Helper()
		db, err := bbolt.Open(path, 0o600, nil)
		assertNoError(t, err)
		store, err := NewBboltStore(db)
		assertNoError(t, err)
		fsm.swapServices.swapStore = store
		return db
	}
	db := open()
	store := fsm.swapServices.swapStore.(*bboltStore)
	assertNoError(t, store.Create(fsm))
	wallet.sendErr = errNodeDown
	done, err := fsm.Recover()
	assertNoError(t, err)
	assertEqual(t, false, done)
	assertNoError(t, db.Close())

	db = open()
	t.Cleanup(func() { assertNoError(t, db.Close()) })
	svc := NewSwapService(fsm.swapServices)
	wallet.sendErr = nil
	assertNoError(t, svc.RecoverSwaps())
	active, err := svc.ListActiveSwaps()
	assertNoError(t, err)
	assertEqual(t, 1, len(active))
	assertEqual(t, StateAwaitPreimageConfirmation, active[0].Current)
	assertEqual(t, 1, wallet.signs)
	if !slices.Equal(wallet.sent, []string{testSignedClaim, testSignedClaim}) {
		t.Fatalf("unexpected claims after restart: %v", wallet.sent)
	}
	wallet.confirmations = bitcoinClaimDepth
	svc.createTimeoutCallback(fsm.SwapId.String())()
	active, err = svc.ListActiveSwaps()
	assertNoError(t, err)
	assertEqual(t, 0, len(active))
	stored, err := svc.GetSwap(fsm.SwapId.String())
	assertNoError(t, err)
	assertEqual(t, State_ClaimedPreimage, stored.Current)
}
