package app

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestServeWebDistRewriteSubPath 验证子路径部署（如 fnOS 网关 /app/musicassistant）下，
// index.html 的绝对资源引用被重写为带 BaseURL 前缀的绝对路径，修复资产 404。
func TestServeWebDistRewriteSubPath(t *testing.T) {
	w := httptest.NewRecorder()
	if !serveWebDist(w, "/", "/app/musicassistant") {
		t.Fatal("serveWebDist should serve embedded index.html")
	}
	body := w.Body.String()
	if !strings.Contains(body, `"/app/musicassistant/assets/`) {
		t.Fatalf("expected base-prefixed asset refs in rewritten index.html; body head:\n%s", head(body))
	}
	// 不应残留未重写的根级绝对引用（src="/assets/ 或 href="/assets/）
	if strings.Contains(body, `="/assets/`) {
		t.Fatalf("un-rewritten absolute asset ref remains; body head:\n%s", head(body))
	}
}

// TestServeWebDistRootNoRewrite 验证根部署（BaseURL 为空）不做重写，维持原行为。
func TestServeWebDistRootNoRewrite(t *testing.T) {
	w := httptest.NewRecorder()
	if !serveWebDist(w, "/", "") {
		t.Fatal("serveWebDist should serve embedded index.html")
	}
	body := w.Body.String()
	if strings.Contains(body, `"/app/`) {
		t.Fatalf("should not inject base prefix when BaseURL empty; body head:\n%s", head(body))
	}
	if !strings.Contains(body, `="/assets/`) {
		t.Fatalf("root deployment should keep original /assets/ refs; body head:\n%s", head(body))
	}
}

// TestServeWebDistAssetUnchanged 验证非 index.html 资产（js/css）不做重写，按原样提供。
func TestServeWebDistAssetUnchanged(t *testing.T) {
	// 取 index.html 中引用的一个真实资产文件名
	w0 := httptest.NewRecorder()
	serveWebDist(w0, "/", "")
	body := w0.Body.String()
	ref := extractAssetRef(body) // e.g. assets/index-XXXX.js
	if ref == "" {
		t.Skip("no asset ref found in index.html; skip")
	}
	w := httptest.NewRecorder()
	if !serveWebDist(w, "/"+ref, "/app/musicassistant") {
		t.Fatalf("serveWebDist should serve asset %s", ref)
	}
	assetBody := w.Body.String()
	if strings.Contains(assetBody, "/app/musicassistant/") {
		t.Fatalf("asset content should not be base-rewritten; got base prefix inside asset")
	}
}

func head(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

// extractAssetRef 从 index.html 提取第一个 /assets/ 引用（去掉前导 / 与引号）。
func extractAssetRef(html string) string {
	for _, marker := range []string{`="/assets/`, `='/assets/`} {
		i := strings.Index(html, marker)
		if i < 0 {
			continue
		}
		rest := html[i+len(marker):]
		j := strings.IndexAny(rest, `"'`)
		if j < 0 {
			continue
		}
		return "assets/" + rest[:j]
	}
	return ""
}
