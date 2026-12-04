//go:build protocolv5 && recoverytestnet && !mainnet

package proto

// Fresh identity and storage; shares consensus rules with historical v5.
const (
	GenesisTime   = 1793577600
	ShareVersion  = 5
	BlockK        = 5
	Magic         = 0x52355443
	NetworkMarker = 7
	NetworkHeader = "network_testnet_recovery_1.h"
)
