//go:build !linux

package brutal

func newFirstPacketAccelerator(dataDir string) *firstPacketAccelerator {
	return newFirstPacketAcceleratorWithBackend(dataDir, nil)
}
