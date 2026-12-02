//go:build !linux

package proc

import "syscall"

func DieWithParent() *syscall.SysProcAttr {
	return nil
}
