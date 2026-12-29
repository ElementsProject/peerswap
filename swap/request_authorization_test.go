package swap

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/elementsproject/peerswap/messages"
)

type requestPolicy struct {
	*dummyPolicy
	allowed bool
}

func (p *requestPolicy) IsPeerAllowed(string) bool { return p.allowed }

type requestLightning struct {
	*dummyLightningClient
	owner        string
	lookupErr    error
	balance      uint64
	probeErr     error
	channelCalls int
	probes       int
}

func (l *requestLightning) HasChannel(peer, scid string) (bool, error) {
	l.channelCalls++
	return peer == l.owner && scid == testSwapChannel, l.lookupErr
}

func (l *requestLightning) SpendableMsat(string) (uint64, error) {
	l.spendableMsatCalled++
	return l.balance, nil
}

func (l *requestLightning) ReceivableMsat(string) (uint64, error) {
	l.receivableMsatCalled++
	return l.balance, nil
}

func (l *requestLightning) ProbePayment(string, uint64) (bool, string, error) {
	l.probes++
	return l.probeErr == nil, "private details", l.probeErr
}

type requestSetup struct {
	services  *SwapServices
	policy    *requestPolicy
	lightning *requestLightning
	network   string
	version   uint8
	scid      string
}

func (r *requestSetup) send(s *SwapService, direction SwapType, id *SwapId, peer string) error {
	if direction == SWAPTYPE_IN {
		return s.OnSwapInRequestReceived(id, peer, &SwapInRequestMessage{
			SwapId: id, Scid: r.scid, Network: r.network, ProtocolVersion: r.version,
			Amount: 100000, PremiumLimit: 10000, Pubkey: getRandom33ByteHexString(),
		})
	}
	return s.OnSwapOutRequestReceived(id, peer, &SwapOutRequestMessage{
		SwapId: id, Scid: r.scid, Network: r.network, ProtocolVersion: r.version,
		Amount: 100000, PremiumLimit: 10000, Pubkey: getRandom33ByteHexString(),
	})
}

func TestIncomingRequestAuthorization(t *testing.T) {
	const peer = "requester"
	for _, direction := range []SwapType{SWAPTYPE_IN, SWAPTYPE_OUT} {
		for _, tc := range []struct {
			name                      string
			configure                 func(*requestSetup)
			lookups, balances, probes int
		}{
			{"disabled", func(r *requestSetup) { r.policy.newSwapsAllowedReturn = false }, 0, 0, 0},
			{"not allowed", func(r *requestSetup) { r.policy.allowed = false }, 0, 0, 0},
			{"suspicious", func(r *requestSetup) { r.policy.isPeerSuspiciousReturn = true }, 0, 0, 0},
			{"bitcoin disabled", func(r *requestSetup) { r.services.bitcoinEnabled = false }, 0, 0, 0},
			{"wrong network", func(r *requestSetup) { r.network = "signet" }, 0, 0, 0},
			{"below minimum", func(r *requestSetup) { r.policy.getMinSwapAmountMsatReturn = 100000001 }, 0, 0, 0},
			{"wrong version", func(r *requestSetup) { r.version++ }, 0, 0, 0},
			{"missing scid", func(r *requestSetup) { r.scid = "" }, 0, 0, 0},
			{"different peer", func(r *requestSetup) { r.lightning.owner = "other" }, 1, 0, 0},
			{"different channel", func(r *requestSetup) { r.scid = "100x2x4" }, 1, 0, 0},
			{"lookup unavailable", func(r *requestSetup) { r.lightning.lookupErr = errors.New("channel metadata") }, 1, 0, 0},
			{"insufficient capacity", func(r *requestSetup) { r.lightning.balance = 123456 }, 1, 1, 0},
			{"probe error", func(r *requestSetup) { r.lightning.probeErr = errors.New("private probe result") }, 1, 1, 1},
			{"accepted", nil, 1, 1, 1},
		} {
			if direction == SWAPTYPE_OUT && tc.name == "probe error" {
				continue
			}
			t.Run(direction.String()+"/"+tc.name, func(t *testing.T) {
				services := getSwapServices(t, nil)
				lightning := &requestLightning{
					dummyLightningClient: services.lightning.(*dummyLightningClient),
					owner:                peer,
					balance:              123456789,
				}
				p := &requestPolicy{dummyPolicy: services.policy.(*dummyPolicy), allowed: true}
				messenger := &suspensionMessenger{}
				services.lightning, services.policy, services.messenger = lightning, p, messenger
				r := requestSetup{
					services: services, lightning: lightning, policy: p,
					scid: testSwapChannel, network: suspensionBitcoinNetwork, version: PEERSWAP_PROTOCOL_VERSION,
				}
				if tc.configure != nil {
					tc.configure(&r)
				}
				id := NewSwapId()
				s := NewSwapService(services)
				assertNoError(t, r.send(s, direction, id, peer))
				assertEqual(t, 0, len(s.pendingRequests))
				assertEqual(t, tc.lookups, lightning.channelCalls)
				assertEqual(t, tc.balances, lightning.spendableMsatCalled+lightning.receivableMsatCalled)
				if direction == SWAPTYPE_IN {
					assertEqual(t, tc.balances, lightning.canSpendCalled)
					assertEqual(t, tc.probes, lightning.probes)
				} else {
					assertEqual(t, 0, lightning.probes)
				}
				if tc.name == "accepted" {
					assertEqual(t, 1, len(s.activeSwaps))
					return
				}
				assertEqual(t, 0, len(s.activeSwaps))
				assertEqual(t, 0, len(services.swapStore.(*dummyStore).dataMap))
				history, err := services.requestedSwapsStore.Get(peer)
				assertNoError(t, err)
				assertEqual(t, 0, len(history))
				assertEqual(t, int(messages.MESSAGETYPE_CANCELED), messenger.kind)
				var cancel CancelMessage
				assertNoError(t, json.Unmarshal(messenger.payload, &cancel))
				assertEqual(t, id.String(), cancel.SwapId.String())
				assertEqual(t, "swap request declined", cancel.Message)
			})
		}
	}
}
