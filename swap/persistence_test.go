package swap

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"go.etcd.io/bbolt"
)

func assertStoreError(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func openSwapStore(t *testing.T, path string) *bboltStore {
	t.Helper()
	db, err := bbolt.Open(path, 0o600, nil)
	assertNoError(t, err)
	t.Cleanup(func() { assertNoError(t, db.Close()) })
	store, err := NewBboltStore(db)
	assertNoError(t, err)
	return store
}

func TestSwapStoreConcurrentCreate(t *testing.T) {
	store := openSwapStore(t, filepath.Join(t.TempDir(), "swaps.db"))
	id := NewSwapId()
	const n = 8
	var swaps [n]*SwapStateMachine
	var results [n]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range swaps {
		swaps[i] = newSwapOutReceiverFSM(id, nil, "peer")
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = store.Create(swaps[i])
		}(i)
	}
	close(start)
	wg.Wait()

	var first *SwapStateMachine
	for i, err := range results {
		if err == nil {
			if first != nil {
				t.Fatal("only one creation can succeed")
			}
			first = swaps[i]
		} else {
			assertStoreError(t, err, ErrAlreadyExists)
		}
	}
	if first == nil {
		t.Fatal("no creation succeeded")
	}
	saved, err := store.GetData(id.String())
	assertNoError(t, err)
	assertEqual(t, true, bytes.Equal(first.Data.PrivkeyBytes, saved.Data.PrivkeyBytes))
}

func TestSwapStoreUpdateRequiresExistingRecord(t *testing.T) {
	store := openSwapStore(t, filepath.Join(t.TempDir(), "swaps.db"))
	swap := newSwapOutReceiverFSM(NewSwapId(), nil, "peer")
	assertStoreError(t, store.UpdateData(swap), ErrDoesNotExist)
	assertNoError(t, store.Create(swap))
	swap.Current = State_ClaimedCsv
	assertNoError(t, store.UpdateData(swap))
	other := newSwapInReceiverFSM(swap.SwapId, nil, "peer")
	assertStoreError(t, store.Create(other), ErrAlreadyExists)
	assertStoreError(t, store.UpdateData(other), ErrAlreadyExists)
	saved, err := store.GetData(swap.SwapId.String())
	assertNoError(t, err)
	assertEqual(t, State_ClaimedCsv, saved.Current)
	assertEqual(t, true, bytes.Equal(swap.Data.PrivkeyBytes, saved.Data.PrivkeyBytes))
}

type watchRecorder struct {
	dummyChain
	mu  sync.Mutex
	ids []string
}

func (w *watchRecorder) AddWaitForCsvTx(id, _ string, _, _, _ uint32, _ []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ids = append(w.ids, id)
}

const testSwapChannel = "100x2x3"

func pendingBitcoinSwap(scid string) *SwapStateMachine {
	id := NewSwapId()
	swap := newSwapOutReceiverFSM(id, nil, "peer")
	swap.Current = State_WaitCsv
	swap.Data.SetState(swap.Current)
	swap.Data.SwapOutRequest = &SwapOutRequestMessage{
		SwapId: id, Network: suspensionBitcoinNetwork, ProtocolVersion: PEERSWAP_PROTOCOL_VERSION,
		Scid: scid, Amount: 100000,
	}
	swap.Data.SwapOutAgreement = &SwapOutAgreementMessage{SwapId: id}
	swap.Data.OpeningTxBroadcasted = &OpeningTxBroadcastedMessage{SwapId: id, TxId: getRandom32ByteHexString()}
	return swap
}

func TestRecoveryKeepsAllSavedSwapsOnChannel(t *testing.T) {
	services := getSwapServices(t, nil)
	services.swapStore = openSwapStore(t, filepath.Join(t.TempDir(), "swaps.db"))
	chain := &watchRecorder{}
	services.bitcoinTxWatcher = chain
	messages := &suspensionMessenger{}
	services.messenger = messages
	first := pendingBitcoinSwap(testSwapChannel)
	second := pendingBitcoinSwap("100:2:3")
	finished := pendingBitcoinSwap(testSwapChannel)
	finished.Current = State_ClaimedCsv
	for _, swap := range []*SwapStateMachine{first, second, finished} {
		assertNoError(t, services.swapStore.Create(swap))
	}

	s := NewSwapService(services)
	assertNoError(t, s.Start())
	checkRetransmission := func() {
		t.Helper()
		id := first.SwapId
		assertStoreError(t, s.OnSwapOutRequestReceived(id, "peer", first.Data.SwapOutRequest), AlreadyExistsError)
		req := &SwapInRequestMessage{SwapId: id, Network: suspensionBitcoinNetwork}
		assertStoreError(t, s.OnSwapInRequestReceived(id, "peer", req), AlreadyExistsError)
		assertError(t, s.OnSwapOutRequestReceived(id, "other", first.Data.SwapOutRequest),
			ErrReceivedMessageFromUnexpectedPeer("other", id).Error())
		assertEqual(t, 0, len(messages.payload))
		saved, err := s.GetSwap(id.String())
		assertNoError(t, err)
		assertEqual(t, State_WaitCsv, saved.Current)
		assertEqual(t, true, bytes.Equal(first.Data.PrivkeyBytes, saved.Data.PrivkeyBytes))
		assertEqual(t, first.Data.OpeningTxBroadcasted.TxId, saved.Data.OpeningTxBroadcasted.TxId)
	}
	checkRetransmission()
	next := pendingBitcoinSwap(testSwapChannel)
	var busy ActiveSwapError
	assertEqual(t, true, errors.As(s.createSwap(next), &busy))
	assertNoError(t, s.RecoverSwaps())
	assertEqual(t, 2, len(chain.ids))
	assertEqual(t, true, slices.Contains(chain.ids, first.SwapId.String()))
	assertEqual(t, true, slices.Contains(chain.ids, second.SwapId.String()))
	active, err := s.GetActiveSwap(first.SwapId.String())
	assertNoError(t, err)
	checkRetransmission()
	assertStoreError(t, s.createSwap(first), AlreadyExistsError)
	stillActive, err := s.GetActiveSwap(first.SwapId.String())
	assertNoError(t, err)
	assertEqual(t, true, active == stillActive)
	assertNoError(t, s.OnCsvPassed(first.SwapId.String()))
	assertEqual(t, true, errors.As(s.createSwap(next), &busy))
	assertNoError(t, s.OnCsvPassed(second.SwapId.String()))
	assertNoError(t, s.createSwap(next))
}

type failingCreateStore struct {
	Store
	err error
}

func (s failingCreateStore) Create(*SwapStateMachine) error { return s.err }

func TestFailedCreateReleasesRequest(t *testing.T) {
	services := getSwapServices(t, nil)
	store := openSwapStore(t, filepath.Join(t.TempDir(), "swaps.db"))
	failure := errors.New("write failed")
	services.swapStore = failingCreateStore{store, failure}
	messages := &suspensionMessenger{}
	services.messenger = messages
	s := NewSwapService(services)
	req := pendingBitcoinSwap(testSwapChannel).Data.SwapOutRequest
	req.Pubkey = getRandom33ByteHexString()
	req.PremiumLimit = 10000
	id := req.SwapId
	assertNoError(t, s.reserveRequest(id, "peer"))
	assertStoreError(t, s.OnSwapOutRequestReceived(id, "peer", req), AlreadyExistsError)
	s.releaseRequest(id.String())
	assertStoreError(t, s.OnSwapOutRequestReceived(id, "peer", req), failure)
	assertEqual(t, 0, len(messages.payload))
	_, err := s.GetActiveSwap(id.String())
	assertStoreError(t, err, ErrSwapDoesNotExist)
	_, err = s.GetSwap(id.String())
	assertStoreError(t, err, ErrDataNotAvailable)
	services.swapStore = store
	assertNoError(t, s.OnSwapOutRequestReceived(id, "peer", req))
	saved, err := s.GetSwap(id.String())
	assertNoError(t, err)
	assertEqual(t, State_SwapOutReceiver_AwaitFeeInvoicePayment, saved.Current)
}
