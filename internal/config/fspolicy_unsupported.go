//go:build !linux && !darwin && !windows

package config

import "os"

// Any other GOOS: the file-identity and lock primitives are not verified, so
// every private-file operation is refused.

var prims fsPrims = unsupportedPrims{}

type unsupportedPrims struct{}

func (unsupportedPrims) openDir(string) (fsDir, error) { return nil, ErrSSHPlatformUnsupported }

func openOpenSSH(string, bool) (*os.File, string, error) { return nil, "", ErrSSHPlatformUnsupported }
