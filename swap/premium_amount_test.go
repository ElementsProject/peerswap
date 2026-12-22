package swap

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil"
)

func TestAgreementPremiumBounds(t *testing.T) {
	const amount = 100_000
	key := strings.Repeat("01", 33)
	for _, tc := range []struct {
		name string
		fee  int64
		want uint64
	}{
		{"discount", -500, amount - 500},
		{"one satoshi left", 1 - amount, 1},
		{"no fee", 0, amount},
		{"surcharge", 500, amount + 500},
		{"zero net amount", -amount, 0},
		{"excessive discount", -amount - 1, 0},
		{"full surcharge", amount, 0},
		{"minimum signed value", math.MinInt64, 0},
		{"maximum signed value", math.MaxInt64, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &SwapData{SwapInRequest: &SwapInRequestMessage{Amount: amount, PremiumLimit: amount}}
			out := &SwapData{SwapOutRequest: &SwapOutRequestMessage{Amount: amount, PremiumLimit: amount}}
			inMsg := &SwapInAgreementMessage{Pubkey: key, Premium: tc.fee}
			outMsg := &SwapOutAgreementMessage{Pubkey: key, Premium: tc.fee}
			assertEqual(t, tc.want != 0, inMsg.Validate(in) == nil)
			assertEqual(t, tc.want != 0, outMsg.Validate(out) == nil)

			// Stored agreements also have to pass the check on recovery.
			in.SwapInAgreement, out.SwapOutAgreement = inMsg, outMsg
			guard := CheckPremiumAmount{next: &NoOpAction{}}
			want := NoOp
			if tc.want == 0 {
				want = Event_ActionFailed
			}
			assertEqual(t, want, guard.Execute(nil, in))
			assertEqual(t, want, guard.Execute(nil, out))
			assertEqual(t, tc.want, in.GetOpeningTXAmount())
			assertEqual(t, tc.want, out.GetClaimAmount())
		})
	}
}

func TestSwapAmountBounds(t *testing.T) {
	for _, amount := range []uint64{0, btcutil.MaxSatoshi + 1, math.MaxUint64} {
		if err := validateClaimInvoice(0, 0, amount, timelockPolicy{}); !errors.Is(err, errSwapAmount) {
			t.Fatalf("amount %d returned %v, want an amount error", amount, err)
		}
	}
	assertEqual(t, uint64(0), amountWithPremium(btcutil.MaxSatoshi, 1))
	assertEqual(t, uint64(btcutil.MaxSatoshi), amountWithPremium(btcutil.MaxSatoshi-1, 1))
	assertNoError(t, validateClaimInvoice(btcutil.MaxSatoshi*1000, 0, btcutil.MaxSatoshi, timelockPolicy{}))
}
