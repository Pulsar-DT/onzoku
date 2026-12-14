//go:build !unix

package sonic

import (
	"os/exec"
	"time"
)

func configureWorkerCmd(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}

func killWorkerProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
