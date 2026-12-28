//go:build crashtest

package crash

import (
	"os"
	"syscall"
)

// At kills the process, with no chance to clean up, if HERMOD_CRASH_AT names this point.
func At(point string) {
	if os.Getenv("HERMOD_CRASH_AT") == point {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
}
