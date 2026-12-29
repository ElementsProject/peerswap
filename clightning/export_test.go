package clightning

import (
	"github.com/elementsproject/glightning/gbitcoin"
	"github.com/elementsproject/glightning/glightning"
	"github.com/elementsproject/peerswap/onchain"
)

// NewWalletForTest returns a client with only the dependencies of the on-chain
// wallet. Tests that use the testframework can not be in this package.
func NewWalletForTest(
	version string,
	lightning *glightning.Lightning,
	bitcoin *gbitcoin.Bitcoin,
	chain *onchain.BitcoinOnChain,
) *ClightningClient {
	return &ClightningClient{version: version, glightning: lightning, gbitcoin: bitcoin, bitcoinChain: chain}
}
