package swap

import (
	"errors"

	"github.com/btcsuite/btcd/btcutil"
)

var (
	errSwapAmount  = errors.New("swap amount out of range")
	errSwapPremium = errors.New("premium out of range for swap amount")
)

func validSwapAmount(amount uint64) bool {
	return amount > 0 && amount <= btcutil.MaxSatoshi
}

// amountWithPremium returns zero for invalid terms. Both the base and
// adjusted amounts must be positive and safe to convert to millisatoshis.
func amountWithPremium(amount uint64, fee int64) uint64 {
	if !validSwapAmount(amount) {
		return 0
	}
	base := int64(amount)
	if fee <= -base || fee >= base || fee > btcutil.MaxSatoshi-base {
		return 0
	}
	return uint64(base + fee)
}
