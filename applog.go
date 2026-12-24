package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	appLogMu        sync.Mutex
	appLogFile      *os.File
	currentScanLog  *os.File
	currentScanPath string
	currentLogsDir  string
)

var configuredLogDir string

func initAppLogging(logDir string) {
	appLogMu.Lock()
	defer appLogMu.Unlock()
	if appLogFile != nil {
		_ = appLogFile.Close()
		appLogFile = nil
	}
	if currentScanLog != nil {
		_ = currentScanLog.Close()
		currentScanLog = nil
	}
	currentScanPath = ""
	currentLogsDir = strings.TrimSpace(logDir)
	if currentLogsDir == "" {
		return
	}
	_ = os.MkdirAll(currentLogsDir, 0755)
	f, err := os.OpenFile(filepath.Join(currentLogsDir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err == nil {
		appLogFile = f
	}
}

func appendLogFile(f *os.File, prefix, format string, args ...any) {
	if f == nil {
		return
	}
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05.000"), prefix, fmt.Sprintf(format, args...))
	_, _ = f.WriteString(line)
}

func logApp(format string, args ...any) {
	appLogMu.Lock()
	defer appLogMu.Unlock()
	appendLogFile(appLogFile, "APP", format, args...)
}

func beginScanLog() string {
	appLogMu.Lock()
	defer appLogMu.Unlock()
	if currentScanLog != nil {
		_ = currentScanLog.Close()
		currentScanLog = nil
	}
	if currentLogsDir == "" {
		return ""
	}
	name := "scan-" + time.Now().Format("20060102-150405") + ".log"
	p := filepath.Join(currentLogsDir, name)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return ""
	}
	currentScanLog = f
	currentScanPath = p
	appendLogFile(currentScanLog, "SCAN", "===== 开始新的扫描日志 =====")
	appendLogFile(appLogFile, "APP", "扫描日志文件: %s", p)
	return p
}

func logScan(format string, args ...any) {
	appLogMu.Lock()
	defer appLogMu.Unlock()
	appendLogFile(currentScanLog, "SCAN", format, args...)
}

func closeScanLog() {
	appLogMu.Lock()
	defer appLogMu.Unlock()
	if currentScanLog != nil {
		appendLogFile(currentScanLog, "SCAN", "===== 扫描日志结束 =====")
		_ = currentScanLog.Sync()
		_ = currentScanLog.Close()
		currentScanLog = nil
	}
}

func latestScanLogPath(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "scan-") && strings.HasSuffix(e.Name(), ".log") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return filepath.Join(dir, names[len(names)-1])
}

func tailFile(path string, n int) []string {
	if n <= 0 || n > 5000 {
		n = 500
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	const maxRead = 2 * 1024 * 1024
	start := int64(0)
	if st.Size() > maxRead {
		start = st.Size() - maxRead
	}
	buf := make([]byte, st.Size()-start)
	_, _ = f.ReadAt(buf, start)
	lines := strings.Split(strings.ReplaceAll(string(buf), "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func logsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	appLogMu.Lock()
	dir := currentLogsDir
	appLogMu.Unlock()
	typ := strings.ToLower(queryValue(req, "type"))
	n := parseIntSafe(queryValue(req, "tail"), 500)
	path := ""
	if typ == "scan" {
		path = latestScanLogPath(dir)
		if path == "" {
			// keep showing a previously known path if available
			path = ""
		}
	} else {
		path = filepath.Join(dir, "app.log")
	}
	lines := []string{}
	if path != "" {
		lines = tailFile(path, n)
	}
	if lines == nil {
		lines = []string{}
	}
	sendJson(w, 200, map[string]any{
		"ok": true, "dir": dir, "path": path, "lines": lines,
		"latestScan": latestScanLogPath(dir),
	})
}

func logDownloadHandler(a *App, w http.ResponseWriter, req *http.Request) {
	appLogMu.Lock()
	dir := currentLogsDir
	appLogMu.Unlock()
	typ := strings.ToLower(queryValue(req, "type"))
	var path string
	if typ == "scan" {
		path = latestScanLogPath(dir)
	} else {
		path = filepath.Join(dir, "app.log")
	}
	if path == "" {
		serveErrorText(w, 404, "no log")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		serveErrorText(w, 404, "no log")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(path)+`"`)
	http.ServeContent(w, req, filepath.Base(path), time.Now(), f)
}
