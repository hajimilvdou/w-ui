//go:build !linux

package brutal

import "errors"

const (
	TCPBrutalParams          = 23301
	TCPBrutalVersion         = 23302
	MinBrutalRateBytesPerSec = 65536
	MinBrutalCwndGain        = 5
	MaxBrutalCwndGain        = 80
)

var errUnsupportedOS = errors.New("tcp brutal/skyline is only supported on Linux")

func SetTCPCongestion(fd int, algo string) error                                            { return errUnsupportedOS }
func GetTCPCongestion(fd int) (string, error)                                               { return "", errUnsupportedOS }
func SetBrutalParams(fd int, rateBytesPerSec uint64, cwndGain uint32, groupID uint64) error { return errUnsupportedOS }
func setBrutalParamsAware(fd int, rateBytesPerSec uint64, cwndGain uint32, groupID uint64) (bool, error) {
	return false, errUnsupportedOS
}
func GetBrutalVersion(fd int) (uint32, error)        { return 0, errUnsupportedOS }
func ProbeBrutalModuleVersion() (string, bool, bool) { return "", false, false }
func ReadTCPInfo(fd int) (SocketMetrics, error)      { return SocketMetrics{}, errUnsupportedOS }
