//go:build linux

package main

import (
	"os"
	"os/exec"
	"syscall"
)

func configureChildCredentials(cmd *exec.Cmd, uid, gid int) {
	if os.Geteuid() == 0 && uid > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: uint32(uid),
				Gid: uint32(gid),
			},
		}
	}
}
