//go:build !unix

package clash

import "os/exec"

func inOwnGroup(cmd *exec.Cmd) {}
