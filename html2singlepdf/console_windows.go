//go:build windows

package main

import (
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleCP    = kernel32.NewProc("SetConsoleCP")
	procSetConsoleOutCP = kernel32.NewProc("SetConsoleOutputCP")
	procGetConsoleProcs = kernel32.NewProc("GetConsoleProcessList")
)

// setConsoleUTF8 把 Windows 控制台代码页切到 UTF-8，避免中文输出乱码。
func setConsoleUTF8() {
	procSetConsoleCP.Call(65001)
	procSetConsoleOutCP.Call(65001)
}

// consoleProcessCount 返回附着在当前控制台上的进程数。
// 双击或拖拽到 exe 启动时，控制台只属于自己（返回 1）；从终端启动时会包含 shell（>=2）。
func consoleProcessCount() int {
	var pids [8]uint32
	n, _, _ := procGetConsoleProcs.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	runtime.KeepAlive(pids)
	return int(n)
}
