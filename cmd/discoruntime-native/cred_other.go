//go:build !linux

package main

import "os/exec"

func configureChildCredentials(_ *exec.Cmd, _, _ int) {}
