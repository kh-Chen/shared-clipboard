// Package webui 内嵌 Vite 构建产物（web/dist 构建后复制到 internal/webui/dist）。
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// FS 返回以 dist 为根的只读文件系统。
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
