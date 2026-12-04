// free signals: https://194-242-56-10.sslip.io/m/gh
//go:build protocolv5 && !mainnet && !recoverytestnet

package proto

// Isolated strict-signature candidate; requires its own database and node data.
const (
	GenesisTime   = 1790121600
	ShareVersion  = 5
	BlockK        = 5
	Magic         = 0x54355443
	NetworkMarker = 5
	NetworkHeader = "network_testnet_v5.h"
)
