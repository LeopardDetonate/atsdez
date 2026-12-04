//go:build !protocolv4 && !protocolv5 && !mainnet

package proto

// This profile is compile-time only. Candidate profiles require separate data.
const (
	GenesisTime   = 1790121600
	ShareVersion  = 3
	BlockK        = 5
	Magic         = 0x33545343
	NetworkMarker = 0
	NetworkHeader = "network_legacy.h"
)
