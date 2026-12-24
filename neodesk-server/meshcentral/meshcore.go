package meshcentral

import (
	"crypto/sha512"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed assets/neocore.js assets/win-virtual-terminal.js
var embeddedAssets embed.FS

// CoreAssets holds NeoCore (AGPL) pushed to MeshAgent after handshake.
type CoreAssets struct {
	CoreModule     []byte // the script
	CoreModuleHash []byte // 48-byte SHA-384 of coreImage(CoreModule)
	Version        string
}

// LoadCoreAssets reads meshcore from disk override or embedded bundle.
func LoadCoreAssets(version string, assetsDir string) (*CoreAssets, error) {
	corePath := filepath.Join(assetsDir, "neocore.js")
	core, err := readAsset(corePath, "assets/neocore.js")
	if err != nil {
		return nil, fmt.Errorf("meshcore: %w", err)
	}
	core, err = withWindowsTerminal(core)
	if err != nil {
		return nil, err
	}
	h := sha512.Sum384(coreImage(core))
	return &CoreAssets{
		CoreModule:     core,
		CoreModuleHash: h[:],
		Version:        version,
	}, nil
}

// withWindowsTerminal adds the module behind a terminal on Windows to the
// core: agents don't bring it, MeshCentral's server sends it with its core
// too. It comes last, so the core's own first line stays its first.
func withWindowsTerminal(core []byte) ([]byte, error) {
	module, err := embeddedAssets.ReadFile("assets/win-virtual-terminal.js")
	if err != nil {
		return nil, fmt.Errorf("meshcore: %w", err)
	}
	text, err := json.Marshal(string(module))
	if err != nil {
		return nil, fmt.Errorf("meshcore: %w", err)
	}
	return fmt.Appendf(core, "\nif (process.platform === 'win32') { addModule('win-virtual-terminal', %s); }\n", text), nil
}

func readAsset(path, embedName string) ([]byte, error) {
	if path != "" {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return data, nil
		}
	}
	return embeddedAssets.ReadFile(embedName)
}

// coreImage is the core as an agent stores and hashes it: four zero bytes,
// which the agent skips when it runs the core, and the script.
func coreImage(core []byte) []byte {
	return append(make([]byte, 4, 4+len(core)), core...)
}

// BuildCoreModulePacket returns the cmd 10 packet with the core: the SHA-384
// of the image and the image. An agent drops an image that doesn't match the
// hash and reports that it runs no core.
func BuildCoreModulePacket(core []byte) []byte {
	image := coreImage(core)
	hash := sha512.Sum384(image)
	pkt := make([]byte, 4, 4+len(hash)+len(image))
	binaryPutU16(pkt, 0, cmdCoreModule)
	pkt = append(pkt, hash[:]...)
	return append(pkt, image...)
}

// BuildCoreOkPacket returns cmd 16 (core approved).
func BuildCoreOkPacket() []byte {
	p := make([]byte, 4)
	binaryPutU16(p, 0, cmdCoreOk)
	return p
}

// BuildCoreModuleHashRequest requests agent core hash (cmd 11).
func BuildCoreModuleHashRequest() []byte {
	p := make([]byte, 4)
	binaryPutU16(p, 0, cmdCoreModuleHash)
	binaryPutU16(p, 2, 0)
	return p
}

func binaryPutU16(b []byte, off int, v uint16) {
	b[off] = byte(v >> 8)
	b[off+1] = byte(v)
}
