package swap

import (
	"errors"
	"fmt"
)

// ErrNewLiquidSwapsDisabled applies only to new swaps. Liquid services must
// remain enabled so that persisted swaps can still be recovered.
var ErrNewLiquidSwapsDisabled = errors.New("new L-BTC swaps are disabled due to the Liquid network security incident")

func (s *SwapService) rejectNewLiquidSwap(id *SwapId, peer string) error {
	payload, kind, err := MarshalPeerswapMessage(&CancelMessage{
		SwapId:  id,
		Message: ErrNewLiquidSwapsDisabled.Error(),
	})
	if err != nil {
		return err
	}
	if err := s.swapServices.messenger.SendMessage(peer, payload, kind); err != nil {
		return fmt.Errorf("%w: sending cancellation: %w", ErrNewLiquidSwapsDisabled, err)
	}
	return ErrNewLiquidSwapsDisabled
}
