package app

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// Vue 前端构建产物（web/ 工程经 `npm run build` 生成后同步到此处）。
// 打包（build.sh）时重新生成；仓库内提交一份当前产物，保证未装 npm 的环境也能 go build。
//
//go:embed all:webdist
var webDist embed.FS

// webRoot 是嵌入产物去掉 "webdist" 前缀后的根目录。
var webRoot = func() fs.FS {
	sub, err := fs.Sub(webDist, "webdist")
	if err != nil {
		panic(err)
	}
	return sub
}()

// serveWebDist 尝试从嵌入的前端产物提供 rel 路径（"/" 映射到 index.html）。
// base 为部署基础路径（a.BaseURL，形如 "/app/musicassistant"，无尾斜杠）。
// 提供 index.html 且 base 非空时，将其中的绝对资源引用（/assets/...）重写为
// base 前缀的绝对路径——子路径挂载（如 fnOS 网关 /app/musicassistant）下页面
// 资源才能正确加载；根部署（base 为空）不重写，维持原行为。
// 命中则写入响应并返回 true；未命中返回 false，由调用方回退（旧版页面/404）。
func serveWebDist(w http.ResponseWriter, rel string, base string) bool {
	rel = path.Clean(strings.TrimPrefix(rel, "/"))
	if rel == "." || rel == "" {
		rel = "index.html"
	}
	// 防目录穿越（embed.FS 自身也会拒绝非法路径，这里显式拦截）
	if strings.Contains(rel, "..") {
		return false
	}
	data, err := fs.ReadFile(webRoot, rel)
	if err != nil {
		return false
	}
	// 子路径部署：index.html 的绝对资源引用补上 base 前缀，避免浏览器请求根级 /assets/ 而 404。
	// 重写后的引用仍是绝对路径（以 / 开头），无论页面 URL 是否带尾斜杠都正确。
	if rel == "index.html" && base != "" {
		s := string(data)
		s = strings.ReplaceAll(s, `"/assets/`, `"`+base+`/assets/`)
		s = strings.ReplaceAll(s, `'/assets/`, `'`+base+`/assets/`)
		data = []byte(s)
	}
	ext := path.Ext(rel)
	ctype := mime.TypeByExtension(ext)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	// 构建产物文件名带内容哈希（/assets/...）：可长期强缓存。
	// index.html 不带哈希：禁止缓存，保证新版本发布立即生效。
	if strings.HasPrefix(rel, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return true
}
