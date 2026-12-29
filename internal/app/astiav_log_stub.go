//go:build !cgo

package app

// initAstiavLogging 在 !cgo 构建中无内置解码库，无需初始化日志路由。
func initAstiavLogging() {}
