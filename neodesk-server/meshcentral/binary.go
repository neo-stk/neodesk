// Package meshcentral implements the MeshCentral wire-protocol compatibility layer
// for NeoDesk (AGPL). Enables unmodified MeshAgent binaries to register and
// receive remote desktop / terminal / file sessions via /agent.ashx endpoints.
package meshcentral

import (
	"encoding/binary"
)

const (
	sha384Size = 48

	cmdAuthRequest          = 1
	cmdAuthVerify           = 2
	cmdAuthInfo             = 3
	cmdAuthConfirm          = 4
	cmdServerID             = 5
	cmdCoreModule           = 10
	cmdCoreModuleHash       = 11
	cmdCoreOk               = 16
	cmdCompressedCoreModule = 20

	relayProtocolKVM      = 2
	relayProtocolTerminal = 1
	relayProtocolFiles    = 5
	relayProtocolTCP      = 14
)

// Rights of a tunnel, MeshCentral's numbers, which an agent goes by. Remote
// view alone shows the desktop: without remote control the agent takes no
// input and opens no terminal or files.
const (
	meshRightRemoteView = 0x00000100
	meshRightsAll       = 0xFFFFFFFF
)

func readU16(data []byte, off int) uint16 {
	if off+2 > len(data) {
		return 0
	}
	return binary.BigEndian.Uint16(data[off:])
}
