//go:build !windows

package brokerhost

import "os"

func actualParentPID() (int, error) {
	return os.Getppid(), nil
}
