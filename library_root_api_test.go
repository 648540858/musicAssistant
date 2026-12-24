package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLibraryRootHandlerRejectsBadPath(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	req := httptest.NewRequest("POST", "/api/library-root", strings.NewReader(`{"path":"/etc"}`))
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Fatalf("bad path status=%d body=%s", w.Code, w.Body.String())
	}
	var errBody map[string]string
	if e := json.Unmarshal(w.Body.Bytes(), &errBody); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(errBody["error"], "存储卷") {
		t.Errorf("error msg=%q", errBody["error"])
	}
}

func TestApplyLibraryRootsUpdatesAndPersists(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 第二个临时目录作为新音乐库
	root2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(root2, "b.mp3"), testMP3("稻香", "周杰伦", "十一月的萧邦"), 0644); err != nil {
		t.Fatal(err)
	}
	started, busy, warn := applyLibraryRoots(a, []string{root2})
	if warn != "" {
		t.Fatalf("apply warning: %s", warn)
	}
	if !started && !busy {
		t.Fatal("scan should have been started or busy")
	}
	if strings.Join(a.Roots, ",") != root2 {
		t.Errorf("a.Roots=%v want %s", a.Roots, root2)
	}
	// settings.json 持久化
	var stored storedAppSettings
	b, err := os.ReadFile(filepath.Join(a.DataDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if strings.Join(stored.LibraryRoots, ",") != root2 {
		t.Errorf("stored libraryRoots=%v want %s", stored.LibraryRoots, root2)
	}
	// 等待后台扫描结束
	for i := 0; i < 100; i++ {
		a.scanMu.Lock()
		running := a.scanRunning
		a.scanMu.Unlock()
		if !running {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if a.scanRunning {
		t.Skip("scan still running; timing dependent")
	}
}

func TestInitAppPrefersStoredLibraryRoots(t *testing.T) {
	dataDir := t.TempDir()
	settings := `{"providers":["qq"],"scoreWeights":{"title":40,"artist":30,"cover":16,"lyrics":14},"libraryRoots":["/vol1/1000/music"]}`
	if err := os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	a := initApp([]string{"/tmp/cli-root"}, dataDir, []string{"qq"}, "", "missing", "")
	if strings.Join(a.Roots, ",") != "/vol1/1000/music" {
		t.Errorf("a.Roots=%v want /vol1/1000/music", a.Roots)
	}
}

func TestLibraryDirOptionsHandler(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	authorized := t.TempDir()
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", authorized)
	req := httptest.NewRequest("GET", "/api/library-dir-options", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	options, _ := got["options"].([]any)
	has := func(p string) bool {
		for _, o := range options {
			if s, _ := o.(string); s == p {
				return true
			}
		}
		return false
	}
	if !has(authorized) {
		t.Errorf("options=%v 应包含已授权目录 %s", options, authorized)
	}
	if !has(root) {
		t.Errorf("options=%v 应包含当前音乐库目录 %s", options, root)
	}
	current, _ := got["current_roots"].([]any)
	if len(current) != 1 {
		t.Fatalf("current_roots=%v 应只有一个目录", current)
	}
	if s, _ := current[0].(string); s != root {
		t.Errorf("current_roots[0]=%q want %s", s, root)
	}
}
