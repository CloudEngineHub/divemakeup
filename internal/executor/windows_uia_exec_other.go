//go:build !windows

package executor

import "github.com/web-casa/divemakeup/internal/domain"

func tryUIADirectInvoke(_ domain.Point, _ uintptr) uiaExecStatus {
	return uiaStatusNotHandled
}

func tryUIADirectSetValue(_ uintptr, _ int, _ string) uiaExecStatus {
	return uiaStatusNotHandled
}
