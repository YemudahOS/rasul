//go:build !linux

package monitoring

import "fmt"

func filesystemUsage(string) (filesystemStats, error) {
	return filesystemStats{}, fmt.Errorf("host monitoring requires Linux")
}
