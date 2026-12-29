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
	return signedSwapAmount(amount) > 0
}

// signedSwapAmount returns zero for amounts outside the monetary range.
func signedSwapAmount(amount uint64) int64 {
	if amount > btcutil.MaxSatoshi {
		return 0
	}
	return int64(amount)
}

// amountWithPremium returns zero for invalid terms. Both the base and
// adjusted amounts must be positive and safe to convert to millisatoshis.
func amountWithPremium(amount uint64, fee int64) uint64 {
	base := signedSwapAmount(amount)
	if base == 0 || fee >= base {
		return 0
	}
	// A positive fee is smaller than the bounded base. Adding a negative
	// fee to a positive base cannot underflow.
	total := base + fee
	if total <= 0 || total > btcutil.MaxSatoshi {
		return 0
	}
	return uint64(total)
}
