package swap

import (
	"errors"
	"testing"

	"github.com/elementsproject/peerswap/messages"
)

func TestPeerMessagesRequireSwapID(t *testing.T) {
	service := NewSwapService(&SwapServices{})
	for _, kind := range []messages.MessageType{
		messages.MESSAGETYPE_SWAPINREQUEST, messages.MESSAGETYPE_SWAPOUTREQUEST,
		messages.MESSAGETYPE_SWAPINAGREEMENT, messages.MESSAGETYPE_SWAPOUTAGREEMENT,
		messages.MESSAGETYPE_OPENINGTXBROADCASTED, messages.MESSAGETYPE_CANCELED,
		messages.MESSAGETYPE_COOPCLOSE,
	} {
		for _, payload := range []string{"null", "{}", `{"swap_id":null}`} {
			err := service.OnMessageReceived("peer", messages.MessageTypeToHexString(kind), []byte(payload))
			if !errors.Is(err, errMissingSwapID) {
				t.Fatalf("type %v with %s: got %v, want missing swap ID", kind, payload, err)
			}
		}
	}
	assertEqual(t, 0, len(service.lastMsgLog))
	assertEqual(t, 0, len(service.activeSwaps))
}

func TestPollMessagesBypassSwapValidation(t *testing.T) {
	service := NewSwapService(&SwapServices{})
	for _, kind := range []messages.MessageType{messages.MESSAGETYPE_POLL, messages.MESSAGETYPE_REQUEST_POLL} {
		assertNoError(t, service.OnMessageReceived("peer", messages.MessageTypeToHexString(kind), []byte("{}")))
	}
	assertEqual(t, 0, len(service.lastMsgLog))
	assertEqual(t, 0, len(service.activeSwaps))
}

func TestUnexpectedAgreementDoesNotChangeSwap(t *testing.T) {
	store := &dummyStore{dataMap: make(map[string]*SwapStateMachine)}
	fsm := newSwapOutSenderFSM(&SwapServices{swapStore: store}, "self", "peer")
	fsm.Current = State_SwapOutSender_AwaitAgreement
	fsm.Data.SwapOutRequest = &SwapOutRequestMessage{SwapId: fsm.SwapId, Network: suspensionBitcoinNetwork}
	// Neither a well-formed nor an invalid swap-in agreement belongs to
	// this swap-out. An invalid one must not trigger a cancellation.
	for _, pubkey := range []string{getRandom33ByteHexString(), ""} {
		msg := &SwapInAgreementMessage{SwapId: fsm.SwapId, Pubkey: pubkey}
		done, err := fsm.SendEvent(Event_SwapInSender_OnAgreementReceived, msg)
		if done || !errors.Is(err, ErrEventRejected) {
			t.Fatalf("got done=%v, err=%v, want rejected event", done, err)
		}
		assertEqual(t, State_SwapOutSender_AwaitAgreement, fsm.Current)
		if fsm.Data.SwapInAgreement != nil || len(store.dataMap) != 0 {
			t.Fatal("unexpected agreement was applied or persisted")
		}
	}
}

func TestRepeatedOpeningRemainsADuplicate(t *testing.T) {
	fsm := newSwapInReceiverFSM(NewSwapId(), &SwapServices{}, "peer")
	fsm.Current = State_SwapInReceiver_AwaitTxConfirmation
	stored := &OpeningTxBroadcastedMessage{SwapId: fsm.SwapId, TxId: getRandom32ByteHexString()}
	fsm.Data.OpeningTxBroadcasted = stored
	repeated := *stored
	done, err := fsm.SendEvent(Event_OnTxOpenedMessage, &repeated)
	if done || !errors.Is(err, AlreadyExistsError) || fsm.Data.OpeningTxBroadcasted != stored {
		t.Fatalf("got done=%v, err=%v, want harmless duplicate", done, err)
	}
	assertEqual(t, State_SwapInReceiver_AwaitTxConfirmation, fsm.Current)
}
