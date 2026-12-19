//go:build !windows

package main

// setConsoleUTF8 在非 Windows 平台无需处理控制台代码页。
func setConsoleUTF8() {}

// consoleProcessCount 在非 Windows 平台返回 0，表示不从终端交互读取输入、也不暂停退出。
func consoleProcessCount() int { return 0 }
