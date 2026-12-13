// Package loadavg reads the 1-minute load average of the host.
package loadavg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	procPath   = "/proc/loadavg"
	sysctlName = "vm.loadavg"
	sysctlTime = 5 * time.Second
	bitSize    = 64
)

// ErrUnsupported is returned on a platform without a known source of the load average.
var ErrUnsupported = errors.New("load average is not available on " + runtime.GOOS)

// One returns the 1-minute load average. The caller decides what an error means; a caller that
// throttles work must treat an unknown load as too high.
func One() (float64, error) {
	switch runtime.GOOS {
	case "linux":
		data, err := os.ReadFile(procPath)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", procPath, err)
		}
		return parseProc(string(data))
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), sysctlTime)
		defer cancel()
		out, err := exec.CommandContext(ctx, "sysctl", "-n", sysctlName).Output() // #nosec G204 -- fixed command and arguments
		if err != nil {
			return 0, fmt.Errorf("run sysctl -n %s: %w", sysctlName, err)
		}
		return parseSysctl(string(out))
	default:
		return 0, ErrUnsupported
	}
}

// parseProc reads the first field of /proc/loadavg, such as "0.52 0.58 0.59 1/467 12345".
func parseProc(s string) (float64, error) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0, errors.New("parse load average: empty input")
	}
	return parseLoad(fields[0])
}

// parseSysctl reads the first number of the output of sysctl -n vm.loadavg, such as "{ 1.23 1.45 1.67 }".
func parseSysctl(s string) (float64, error) {
	fields := strings.Fields(strings.NewReplacer("{", " ", "}", " ").Replace(s))
	if len(fields) == 0 {
		return 0, errors.New("parse load average: empty input")
	}
	return parseLoad(fields[0])
}

func parseLoad(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, bitSize)
	if err != nil {
		return 0, fmt.Errorf("parse load average %q: %w", s, err)
	}
	if v < 0 {
		return 0, fmt.Errorf("parse load average %q: negative", s)
	}
	return v, nil
}
