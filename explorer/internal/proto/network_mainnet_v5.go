// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
//go:build protocolv5 && mainnet

package proto

// November 30 mainnet genesis; requires fresh network-specific storage.
const (
	GenesisTime   = 1795996800
	ShareVersion  = 5
	BlockK        = 6
	Magic         = 0x4d355443
	NetworkMarker = 6
	NetworkHeader = "network_mainnet_v5.h"
)
