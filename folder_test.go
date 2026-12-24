package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
)

func foldersGet(t *testing.T, a *App, query string) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/folders?"+query, nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("folders status=%d body=%s query=%s", w.Code, w.Body.String(), query)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func entriesOf(m map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := m["entries"].([]any); ok {
		for _, v := range arr {
			if em, ok := v.(map[string]any); ok {
				out = append(out, em)
			}
		}
	}
	return out
}

func TestFoldersHandlerPagination(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"d.mp3":         testMP3("晴天", "周杰伦", "叶惠美"),
		"artist1/a.mp3": testMP3("稻香", "周杰伦", "十二新作"),
		"artist1/b.mp3": testMP3("不能说的秘密", "周杰伦", "我很忙"),
		"artist2/c.mp3": testMP3("夜曲", "周杰伦", "十一月的萧邦"),
	})
	// 完整列表：2 个文件夹 + 1 个文件。
	got := foldersGet(t, a, "path="+url.QueryEscape(root))
	if got["total"] != float64(3) {
		t.Errorf("total=%v", got["total"])
	}
	if got["total_dirs"] != float64(2) || got["total_files"] != float64(1) {
		t.Errorf("total_dirs=%v total_files=%v", got["total_dirs"], got["total_files"])
	}
	if got["has_more"] != false {
		t.Errorf("has_more=%v", got["has_more"])
	}
	entries := entriesOf(got)
	if len(entries) != 3 {
		t.Fatalf("entries=%d", len(entries))
	}
	if entries[0]["kind"] != "dir" || entries[1]["kind"] != "dir" || entries[2]["kind"] != "file" {
		t.Errorf("entry kinds=%v", []string{entries[0]["kind"].(string), entries[1]["kind"].(string), entries[2]["kind"].(string)})
	}
	// 文件条目应携带扫描出的元数据。
	if entries[2]["title"] != "晴天" || entries[2]["artist"] != "周杰伦" {
		t.Errorf("file entry=%v", entries[2])
	}

	// 分页：limit=2 只返回首页两页文件夹，has_more 为 true。
	page := foldersGet(t, a, "path="+url.QueryEscape(root)+"&limit=2")
	if len(entriesOf(page)) != 2 || page["has_more"] != true {
		t.Errorf("page0 entries=%d has_more=%v", len(entriesOf(page)), page["has_more"])
	}
	// offset=2 返回最后一页文件。
	tail := foldersGet(t, a, "path="+url.QueryEscape(root)+"&offset=2&limit=2")
	te := entriesOf(tail)
	if len(te) != 1 || te[0]["kind"] != "file" || tail["has_more"] != false {
		t.Errorf("tail entries=%d has_more=%v", len(te), tail["has_more"])
	}
	// 超出总数的 offset 返回空页。
	over := foldersGet(t, a, "path="+url.QueryEscape(root)+"&offset=99&limit=10")
	if len(entriesOf(over)) != 0 || over["has_more"] != false {
		t.Errorf("over-range entries=%d has_more=%v", len(entriesOf(over)), over["has_more"])
	}

	// 子目录分页同样生效。
	sub := foldersGet(t, a, "path="+url.QueryEscape(filepath.Join(root, "artist1"))+"&limit=1")
	se := entriesOf(sub)
	if len(se) != 1 || sub["total"] != float64(2) || sub["has_more"] != true {
		t.Errorf("sub entries=%d total=%v has_more=%v", len(se), sub["total"], sub["has_more"])
	}

	// 路径越界仍应拒绝。
	req := httptest.NewRequest("GET", "/api/folders?path=/etc", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 403 {
		t.Errorf("escape status=%d", w.Code)
	}
}
