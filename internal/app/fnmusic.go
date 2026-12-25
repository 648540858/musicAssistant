package app

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	fnMusicAPIPrefix = "/api/v1"
	fnSignPrefix     = "NDzZTVxnRKP8Z0jXg1VAMonaG8akvh"
	fnSignKey        = "6D5602D4-A342-4799-A0F0-BB795E7167D0"
	fnRequestTimeout = 20 * time.Second
	fnPageSize       = 500
	fnMaxPages       = 40
)

// CLI/env overrides applied on top of <data-dir>/fnmusic.json.
var (
	configuredFnMusicURL  string
	configuredFnMusicUser string
	configuredFnMusicPass string
)

type FnMusicConfig struct {
	URL      string            `json:"url"`
	Username string            `json:"username"`
	Password string            `json:"password"`
	Token    string            `json:"token,omitempty"`
	DeviceID string            `json:"deviceId,omitempty"`
	PathMap  map[string]string `json:"pathMap,omitempty"`
}

type FnMusicStatus struct {
	Configured bool   `json:"configured"`
	LoggedIn   bool   `json:"logged_in"`
	URL        string `json:"url"`
	Username   string `json:"username"`
	ServerName string `json:"server_name,omitempty"`
	Error      string `json:"error,omitempty"`
}

type FnMusicError struct {
	Code        int
	Msg         string
	Status      int
	AuthExpired bool
}

func (e *FnMusicError) Error() string {
	switch {
	case e == nil:
		return ""
	case e.AuthExpired:
		return "飞牛音乐登录已过期，请重新登录"
	case e.Code == 160001:
		return "歌单名称已存在"
	case e.Code == 160002:
		return "歌单数量已达上限"
	case e.Code == 100004:
		return "没有权限执行此操作"
	case e.Code == 100005:
		return "资源不存在或已被删除"
	case e.Code == 100002:
		if e.Msg != "" {
			return "请求参数无效: " + e.Msg
		}
		return "请求参数无效"
	case e.Msg != "":
		return e.Msg
	case e.Code != 0:
		return fmt.Sprintf("飞牛音乐请求失败（code %d）", e.Code)
	case e.Status != 0:
		return fmt.Sprintf("飞牛音乐响应异常（HTTP %d）", e.Status)
	}
	return "飞牛音乐请求失败"
}

func (e *FnMusicError) Is(target error) bool {
	if target == nil {
		return false
	}
	if t, ok := target.(*FnMusicError); ok {
		if t.AuthExpired && e.AuthExpired {
			return true
		}
		if t.Code != 0 && t.Code == e.Code {
			return true
		}
		if t.Code == 0 && t.Msg != "" && e.Msg == t.Msg {
			return true
		}
	}
	return false
}

var (
	errFnMusicNotConfigured = &FnMusicError{Msg: "飞牛音乐未配置，请先填写服务器地址和独立账号"}
	errFnMusicAuthExpired   = &FnMusicError{AuthExpired: true}
	errFnMusicTrackNotFound = &FnMusicError{Msg: "未在飞牛曲库中找到对应歌曲"}
)

type fnEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type fnTrackRaw struct {
	GUID       string         `json:"guid"`
	Title      string         `json:"title"`
	CoverID    string         `json:"coverId"`
	Duration   float64        `json:"duration"`
	IsFavorite bool           `json:"isFavorite"`
	TrackNo    int            `json:"trackNo"`
	DiscNo     int            `json:"discNo"`
	Year       int            `json:"year"`
	Album      fnAlbumRaw     `json:"album"`
	Artists    []fnArtistRaw  `json:"artists"`
	AudioSpec  fnAudioSpecRaw `json:"audioSpec"`
}

type fnAlbumRaw struct {
	GUID        string `json:"guid"`
	Name        string `json:"name"`
	CoverID     string `json:"coverId"`
	ReleaseDate string `json:"releaseDate"`
}

type fnArtistRaw struct {
	GUID    string `json:"guid"`
	Name    string `json:"name"`
	CoverID string `json:"coverId"`
}

type fnAudioSpecRaw struct {
	Path       string  `json:"path"`
	Format     string  `json:"format"`
	Codec      string  `json:"codec"`
	Bitrate    int     `json:"bitrate"`
	SampleRate int     `json:"sampleRate"`
	BitDepth   int     `json:"bitDepth"`
	Size       int64   `json:"size"`
	Duration   float64 `json:"duration"`
}

type FnTrackInfo struct {
	GUID       string  `json:"guid"`
	Title      string  `json:"title"`
	Artist     string  `json:"artist"`
	Album      string  `json:"album"`
	Duration   float64 `json:"duration"`
	CoverID    string  `json:"coverId"`
	Path       string  `json:"path"`
	LocalPath  string  `json:"localPath,omitempty"`
	IsFavorite bool    `json:"isFavorite"`
	Size       int64   `json:"size,omitempty"`
	Format     string  `json:"format,omitempty"`
	Bitrate    int     `json:"bitrate,omitempty"`
	SampleRate int     `json:"sampleRate,omitempty"`
	BitDepth   int     `json:"bitDepth,omitempty"`
	// 当前系统（本地曲库）中对应歌曲的封面元数据，前端据此使用 /api/cover 获取封面。
	LocalHasCover bool  `json:"localHasCover"`
	LocalUpdated  int64 `json:"localUpdated,omitempty"`
}

func (t FnTrackInfo) artistText() string { return normalizeArtist(t.Artist) }

func fnRawToTrack(raw fnTrackRaw, localPath string) FnTrackInfo {
	names := make([]string, 0, len(raw.Artists))
	for _, a := range raw.Artists {
		if n := strings.TrimSpace(a.Name); n != "" {
			names = append(names, n)
		}
	}
	cover := fnCleanCoverID(raw.CoverID)
	if cover == "" {
		cover = fnCleanCoverID(raw.Album.CoverID)
	}
	format := strings.TrimSpace(raw.AudioSpec.Format)
	if format == "" {
		format = strings.TrimSpace(raw.AudioSpec.Codec)
	}
	if format == "" && raw.AudioSpec.Path != "" {
		ext := path.Ext(raw.AudioSpec.Path)
		format = strings.TrimPrefix(ext, ".")
	}
	dur := raw.Duration
	if dur <= 0 && raw.AudioSpec.Duration > 0 {
		dur = raw.AudioSpec.Duration
	}
	return FnTrackInfo{
		GUID:       strings.TrimSpace(raw.GUID),
		Title:      normDisplay(raw.Title),
		Artist:     normalizeArtist(strings.Join(names, " / ")),
		Album:      normDisplay(raw.Album.Name),
		Duration:   dur / 1000.0,
		CoverID:    cover,
		Path:       path.Clean(strings.TrimSpace(raw.AudioSpec.Path)),
		LocalPath:  localPath,
		IsFavorite: raw.IsFavorite,
		Size:       raw.AudioSpec.Size,
		Format:     strings.ToUpper(format),
		Bitrate:    raw.AudioSpec.Bitrate,
		SampleRate: raw.AudioSpec.SampleRate,
		BitDepth:   raw.AudioSpec.BitDepth,
	}
}

type fnPlaylistRaw struct {
	GUID       string `json:"guid"`
	Name       string `json:"name"`
	CoverID    string `json:"coverId"`
	TrackCount any    `json:"trackCount"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

func fnPlaylistCount(v any) int {
	if v == nil {
		return 0
	}
	n := int(asFloat(v))
	if n < 0 {
		return 0
	}
	return n
}

type FnPlaylistInfo struct {
	GUID       string `json:"guid"`
	Name       string `json:"name"`
	CoverID    string `json:"coverId"`
	TrackCount int    `json:"trackCount"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
}

type fnListData struct {
	List  json.RawMessage `json:"list"`
	Total int             `json:"total"`
	Sort  string          `json:"sort"`
}

type fnPlaylistCacheEntry struct {
	tracks []FnTrackInfo
	at     time.Time
}

type fnCoverCacheEntry struct {
	data []byte
	mime string
}

type FnMusicService struct {
	mu           sync.Mutex
	cfg          FnMusicConfig
	configPath   string
	loginRunning bool
	loginDone    chan struct{}
	loginErr     error
	lastErr      string
	serverName   string
	client       *http.Client

	cacheMu       sync.Mutex
	libraryLoadMu sync.Mutex
	favorites     []FnTrackInfo
	favoritesAt   time.Time
	libraryByPath map[string]FnTrackInfo
	libraryByGUID map[string]FnTrackInfo
	libraryAt     time.Time
	playlists     []FnPlaylistInfo
	playlistsAt   time.Time
	playlistSongs map[string]fnPlaylistCacheEntry
	covers        map[string]fnCoverCacheEntry

	pendingMu   sync.Mutex
	pending     []fnMovedTrack
	migrating   bool
	pendingAt   time.Time
	pendingPath string
}

func newFnMusicService(dataDir string) *FnMusicService {
	cfgPath := ""
	pendingPath := ""
	if strings.TrimSpace(dataDir) != "" {
		cfgPath = path.Join(dataDir, "fnmusic.json")
		pendingPath = path.Join(dataDir, "fnmusic_pending.json")
	}
	svc := &FnMusicService{
		configPath:    cfgPath,
		pendingPath:   pendingPath,
		playlistSongs: map[string]fnPlaylistCacheEntry{},
		covers:        map[string]fnCoverCacheEntry{},
		client: &http.Client{
			Timeout: fnRequestTimeout,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		},
	}
	svc.cfg = svc.loadConfig()
	// Environment variables followed by explicit CLI flags; non-empty values win.
	if v := fnFirstEnv("FNMUSIC_URL", "MUSICASSISTANT_FNMUSIC_URL"); v != "" {
		svc.cfg.URL = v
	}
	if v := fnFirstEnv("FNMUSIC_USER", "FNMUSIC_USERNAME", "MUSICASSISTANT_FNMUSIC_USER"); v != "" {
		svc.cfg.Username = v
	}
	if v := fnFirstEnv("FNMUSIC_PASS", "FNMUSIC_PASSWORD", "MUSICASSISTANT_FNMUSIC_PASS"); v != "" {
		svc.cfg.Password = v
	}
	if strings.TrimSpace(configuredFnMusicURL) != "" {
		svc.cfg.URL = configuredFnMusicURL
	}
	if strings.TrimSpace(configuredFnMusicUser) != "" {
		svc.cfg.Username = configuredFnMusicUser
	}
	if strings.TrimSpace(configuredFnMusicPass) != "" {
		svc.cfg.Password = configuredFnMusicPass
	}
	if svc.cfg.URL != "" {
		svc.cfg.URL = fnNormalizeBase(svc.cfg.URL)
	}
	svc.pending = svc.loadPending()
	return svc
}

func fnFirstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func (s *FnMusicService) loadConfig() FnMusicConfig {
	cfg := FnMusicConfig{}
	if s.configPath == "" {
		return cfg
	}
	b, err := os.ReadFile(s.configPath)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(b, &cfg)
	return cfg
}

func (s *FnMusicService) saveConfigLocked() error {
	if s.configPath == "" {
		return nil
	}
	if err := os.MkdirAll(path.Dir(s.configPath), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.configPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0600)
	if err := os.Rename(tmp, s.configPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func fnNormalizeBase(input string) string {
	raw := strings.TrimSpace(input)
	if raw == "" {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(raw), "http://") && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	u.RawQuery = ""
	u.Fragment = ""
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(strings.ToLower(p), "/music") {
		p = p + "/music"
	}
	u.Path = p
	return strings.TrimRight(u.String(), "/")
}

// fnMusicBaseFromRequest derives https://<current-host>/music from the request
// reaching this app (through the fnOS gateway in normal deployments).
func fnMusicBaseFromRequest(req *http.Request) string {
	if req == nil {
		return ""
	}
	// Prefer the browser Referer origin when present, because a gateway may
	// rewrite Host / X-Forwarded-* while Referer keeps the external origin.
	if ref := strings.TrimSpace(req.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			return fnNormalizeBase(u.Scheme + "://" + u.Host)
		}
	}
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	if xf := strings.TrimSpace(req.Header.Get("X-Forwarded-Proto")); xf != "" {
		part := strings.TrimSpace(strings.Split(xf, ",")[0])
		if strings.EqualFold(part, "https") || strings.EqualFold(part, "http") {
			scheme = strings.ToLower(part)
		}
	}
	host := strings.TrimSpace(req.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(req.Host)
	}
	if host != "" && strings.Contains(host, ",") {
		host = strings.TrimSpace(strings.Split(host, ",")[0])
	}
	if host == "" {
		return ""
	}
	return fnNormalizeBase(scheme + "://" + host)
}

func fnValidateBase(input string) (string, error) {
	norm := fnNormalizeBase(input)
	if norm == "" {
		return "", errors.New("请输入正确的飞牛音乐服务器地址")
	}
	u, err := url.Parse(norm)
	if err != nil || u.Host == "" {
		return "", errors.New("请输入正确的飞牛音乐服务器地址")
	}
	return norm, nil
}

func (s *FnMusicService) GetConfig() FnMusicConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *FnMusicService) IsConfigured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configuredLocked()
}

func (s *FnMusicService) configuredLocked() bool {
	return strings.TrimSpace(s.cfg.URL) != "" &&
		strings.TrimSpace(s.cfg.Username) != "" &&
		(s.cfg.Password != "" || strings.TrimSpace(s.cfg.Token) != "")
}

func (s *FnMusicService) Status() FnMusicStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	configured := s.configuredLocked()
	loggedIn := configured && strings.TrimSpace(s.cfg.Token) != "" && s.loginErr == nil
	return FnMusicStatus{
		Configured: configured,
		LoggedIn:   loggedIn,
		URL:        s.cfg.URL,
		Username:   s.cfg.Username,
		ServerName: s.serverName,
		Error:      s.lastErr,
	}
}

// UpdateConfig saves independent-account settings. An empty password preserves
// the existing saved password so the UI never needs to echo it back.
func (s *FnMusicService) UpdateConfig(rawURL, username, password string) error {
	norm, err := fnValidateBase(rawURL)
	if err != nil {
		return err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return errors.New("请输入飞牛音乐账号")
	}
	s.mu.Lock()
	old := s.cfg
	oldURL := fnNormalizeBase(old.URL)
	if password == "" {
		password = old.Password
	}
	if password == "" {
		s.mu.Unlock()
		return errors.New("请输入飞牛音乐密码")
	}
	s.cfg.URL = norm
	s.cfg.Username = username
	s.cfg.Password = password
	if oldURL != norm || old.Username != username || old.Password != password {
		s.cfg.Token = ""
	}
	if s.cfg.DeviceID == "" {
		s.cfg.DeviceID = fnNewDeviceID()
	}
	s.loginErr = nil
	s.lastErr = ""
	err = s.saveConfigLocked()
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("保存飞牛音乐配置失败: %w", err)
	}
	s.clearCaches()
	return nil
}

// UpdateConfigAndLogin 更新飞牛音乐账号并立即登录：
// 登录成功后才落盘保存配置；登录失败时恢复原配置且不落盘，
// 避免误输入的账号密码被保存。
func (s *FnMusicService) UpdateConfigAndLogin(rawURL, username, password string) error {
	s.mu.Lock()
	old := s.cfg
	norm, err := fnValidateBase(rawURL)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		s.mu.Unlock()
		return errors.New("请输入飞牛音乐账号")
	}
	if password == "" {
		password = old.Password
	}
	if password == "" {
		s.mu.Unlock()
		return errors.New("请输入飞牛音乐密码")
	}
	oldURL := fnNormalizeBase(old.URL)
	s.cfg.URL = norm
	s.cfg.Username = username
	s.cfg.Password = password
	if oldURL != norm || old.Username != username || old.Password != password {
		s.cfg.Token = ""
	}
	if s.cfg.DeviceID == "" {
		s.cfg.DeviceID = fnNewDeviceID()
	}
	s.loginErr = nil
	s.lastErr = ""
	s.mu.Unlock()

	loginErr := s.Login()
	s.mu.Lock()
	if loginErr != nil {
		// 登录失败：恢复原配置，不落盘。
		s.cfg = old
		s.loginErr = loginErr
		s.lastErr = loginErr.Error()
	} else if saveErr := s.saveConfigLocked(); saveErr != nil {
		// 登录成功但落盘失败（Login 内部保存失败时只记日志，这里兜底重试）。
		s.mu.Unlock()
		return fmt.Errorf("保存飞牛音乐配置失败: %w", saveErr)
	}
	s.mu.Unlock()
	s.clearCaches()
	return loginErr
}

func (s *FnMusicService) clearCaches() {
	s.cacheMu.Lock()
	s.favorites = nil
	s.favoritesAt = time.Time{}
	s.libraryByPath = nil
	s.libraryByGUID = nil
	s.libraryAt = time.Time{}
	s.playlists = nil
	s.playlistsAt = time.Time{}
	s.playlistSongs = map[string]fnPlaylistCacheEntry{}
	s.covers = map[string]fnCoverCacheEntry{}
	s.cacheMu.Unlock()
}

func fnNewDeviceID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func fnMD5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func fnSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// fnSignPayload implements the same body/query hash as the official frontend.
func fnSignPayload(method, rawURL string, body []byte) string {
	if !strings.EqualFold(method, "GET") {
		return fnMD5Hex(string(body))
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fnMD5Hex("")
	}
	vals := u.Query()
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		for _, v := range vals[k] {
			if v == "undefined" || v == "null" {
				continue
			}
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	encoded := strings.ReplaceAll(strings.Join(parts, "&"), "+", "%20")
	encoded = strings.ReplaceAll(encoded, "%7E", "~")
	decoded, err := url.PathUnescape(encoded)
	if err != nil {
		return fnMD5Hex(encoded)
	}
	return fnMD5Hex(decoded)
}

func fnAuthx(method, rawURL string, body []byte) string {
	nonce := strconv.Itoa(100000 + fnRandInt(900000))
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	payload := fnSignPayload(method, rawURL, body)
	u, _ := url.Parse(rawURL)
	p := ""
	if u != nil {
		p = u.Path
	}
	sign := fnMD5Hex(strings.Join([]string{fnSignPrefix, p, nonce, ts, payload, fnSignKey}, "_"))
	return "nonce=" + nonce + "&timestamp=" + ts + "&sign=" + sign
}

func fnRandInt(n int) int {
	if n <= 0 {
		return 0
	}
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return int(time.Now().UnixNano() % int64(n))
	}
	v := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if v < 0 {
		v = -v
	}
	return v % n
}

func fnParseEnvelope(b []byte) (fnEnvelope, bool) {
	var env fnEnvelope
	if len(bytes.TrimSpace(b)) == 0 {
		return env, false
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return env, false
	}
	return env, true
}

func fnIsAuthExpired(status int, env fnEnvelope, ok bool) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	return ok && (env.Code == 99999 || env.Code == 120001)
}

func fnErrorFromResponse(status int, env fnEnvelope, ok bool) error {
	if fnIsAuthExpired(status, env, ok) {
		return &FnMusicError{AuthExpired: true, Status: status, Code: env.Code, Msg: env.Msg}
	}
	if ok && env.Code != 0 && env.Code != 200 {
		return &FnMusicError{Code: env.Code, Msg: strings.TrimSpace(env.Msg), Status: status}
	}
	if status < 200 || status >= 300 {
		return &FnMusicError{Status: status, Msg: strings.TrimSpace(string(env.Msg))}
	}
	return nil
}

func fnDecodeListRaw(raw json.RawMessage) (fnListData, error) {
	var d fnListData
	if len(raw) == 0 || string(raw) == "null" {
		return d, nil
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return d, err
	}
	return d, nil
}

func (s *FnMusicService) baseAndToken() (string, string, FnMusicConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := fnNormalizeBase(s.cfg.URL)
	token := strings.TrimSpace(s.cfg.Token)
	cfg := s.cfg
	if !s.configuredLocked() {
		return "", "", cfg, errFnMusicNotConfigured
	}
	return base, token, cfg, nil
}

// requestOnce performs one signed HTTP request with the supplied token.
func (s *FnMusicService) requestOnce(base, method, apiPath string, query url.Values, body []byte, token string) (int, []byte, http.Header, error) {
	u, err := url.Parse(strings.TrimRight(base, "/") + apiPath)
	if err != nil {
		return 0, nil, nil, err
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	rawURL := u.String()
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36 MusicAssistant")
	req.Header.Set("authx", fnAuthx(method, rawURL, body))
	if token != "" {
		req.Header.Set("Cookie", "music-token="+token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, resp.Header, err
	}
	return resp.StatusCode, b, resp.Header, nil
}

func (s *FnMusicService) doPasswordLogin(cfg FnMusicConfig) (string, string, error) {
	base := fnNormalizeBase(cfg.URL)
	if base == "" {
		return "", "", errors.New("飞牛音乐服务器地址无效")
	}
	username := strings.TrimSpace(cfg.Username)
	if username == "" {
		return "", "", errors.New("飞牛音乐账号不能为空")
	}
	password := cfg.Password
	if password == "" {
		return "", "", errors.New("飞牛音乐密码不能为空，登录过期后无法自动续期")
	}
	deviceID := strings.TrimSpace(cfg.DeviceID)
	if len(deviceID) != 32 {
		deviceID = fnNewDeviceID()
	}
	body, _ := json.Marshal(map[string]string{
		"username": username,
		"password": fnSHA256Hex(password),
		"deviceId": deviceID,
	})
	status, raw, _, err := s.requestOnce(base, "POST", fnMusicAPIPrefix+"/user/password-login", nil, body, "")
	if err != nil {
		return "", "", fmt.Errorf("连接飞牛音乐失败: %v", err)
	}
	env, ok := fnParseEnvelope(raw)
	if !ok {
		if status >= 500 {
			return "", "", errors.New("服务器拒绝了密码登录，请确认使用的是飞牛音乐独立账号")
		}
		return "", "", fmt.Errorf("飞牛音乐响应异常（HTTP %d）", status)
	}
	if status >= 400 || env.Code != 0 {
		msg := strings.TrimSpace(env.Msg)
		if status >= 500 && msg == "" {
			msg = "服务器拒绝了密码登录，请确认使用的是飞牛音乐独立账号"
		}
		if env.Code == 99999 || env.Code == 120001 {
			return "", "", errors.New("飞牛音乐登录失败，请重新登录")
		}
		if msg == "" {
			msg = fmt.Sprintf("飞牛音乐登录失败（code %d）", env.Code)
		}
		return "", "", errors.New(msg)
	}
	var data struct {
		UserToken string `json:"userToken"`
		DeviceID  string `json:"deviceId"`
	}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return "", "", errors.New("飞牛音乐登录响应解析失败")
		}
	}
	token := strings.TrimSpace(data.UserToken)
	if token == "" {
		return "", "", errors.New("登录失败：服务器未返回凭证")
	}
	if strings.TrimSpace(data.DeviceID) != "" {
		deviceID = strings.TrimSpace(data.DeviceID)
	}
	return token, deviceID, nil
}

func (s *FnMusicService) loginSingleflight() error {
	s.mu.Lock()
	if s.loginRunning {
		ch := s.loginDone
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
		err := s.loginErr
		s.mu.Unlock()
		return err
	}
	if !s.configuredLocked() {
		s.mu.Unlock()
		return errFnMusicNotConfigured
	}
	cfg := s.cfg
	s.loginRunning = true
	s.loginDone = make(chan struct{})
	ch := s.loginDone
	s.mu.Unlock()

	token, deviceID, err := s.doPasswordLogin(cfg)

	s.mu.Lock()
	if err == nil {
		s.cfg.Token = token
		s.cfg.DeviceID = deviceID
		s.loginErr = nil
		s.lastErr = ""
		if saveErr := s.saveConfigLocked(); saveErr != nil {
			logApp("飞牛音乐会话保存失败: %v", saveErr)
		}
		logApp("飞牛音乐登录成功: url=%s user=%s", fnNormalizeBase(s.cfg.URL), s.cfg.Username)
	} else {
		s.loginErr = err
		s.lastErr = err.Error()
		logApp("飞牛音乐登录失败: url=%s user=%s err=%v", fnNormalizeBase(s.cfg.URL), s.cfg.Username, err)
	}
	s.loginRunning = false
	close(ch)
	s.mu.Unlock()
	if err == nil {
		// Best-effort server info refresh; ignore failures.
		if cfgInfo, infoErr := s.SysConfig(); infoErr == nil && cfgInfo.ServerName != "" {
			s.mu.Lock()
			s.serverName = cfgInfo.ServerName
			s.mu.Unlock()
		}
	}
	return err
}

// Login forces a fresh independent-account login.
func (s *FnMusicService) Login() error {
	return s.loginSingleflight()
}

func (s *FnMusicService) relogin(failedToken string) error {
	s.mu.Lock()
	configured := s.configuredLocked()
	current := strings.TrimSpace(s.cfg.Token)
	s.mu.Unlock()
	if !configured {
		return errFnMusicNotConfigured
	}
	if current != "" && current != failedToken {
		// Another concurrent request already refreshed the token.
		return nil
	}
	return s.loginSingleflight()
}

// doRequest handles token acquisition, expiry detection, single-flight relogin and one retry.
func (s *FnMusicService) doRequest(method, apiPath string, query url.Values, bodyObj any, binary bool) (int, []byte, http.Header, error) {
	base, token, cfg, err := s.baseAndToken()
	if err != nil {
		return 0, nil, nil, err
	}
	var body []byte
	if bodyObj != nil {
		body, err = json.Marshal(bodyObj)
		if err != nil {
			return 0, nil, nil, err
		}
	}
	if token == "" {
		if cfg.Password == "" {
			return 0, nil, nil, errFnMusicAuthExpired
		}
		if err := s.relogin(""); err != nil {
			return 0, nil, nil, err
		}
		_, token, _, _ = s.baseAndToken()
	}
	status, raw, hdr, err := s.requestOnce(base, method, apiPath, query, body, token)
	if err != nil {
		s.mu.Lock()
		s.lastErr = err.Error()
		s.mu.Unlock()
		return status, raw, hdr, fmt.Errorf("连接飞牛音乐失败: %v", err)
	}
	env, ok := fnParseEnvelope(raw)
	expired := fnIsAuthExpired(status, env, ok)
	if !expired && !binary && status >= 400 {
		// non-401 errors are handled below
	} else if !expired && !binary && ok && env.Code != 0 && env.Code != 200 {
		// normal business error
	} else if !expired && status >= 401 && binary {
		// For binary requests an HTML/JSON error body may still indicate expired.
		if status == http.StatusUnauthorized {
			expired = true
		}
	}
	if status == http.StatusUnauthorized {
		expired = true
	}
	if expired {
		if err := s.relogin(token); err != nil {
			return status, raw, hdr, err
		}
		_, newToken, _, cfgErr := s.baseAndToken()
		if cfgErr != nil {
			return status, raw, hdr, cfgErr
		}
		status, raw, hdr, err = s.requestOnce(base, method, apiPath, query, body, newToken)
		if err != nil {
			return status, raw, hdr, fmt.Errorf("连接飞牛音乐失败: %v", err)
		}
		env, ok = fnParseEnvelope(raw)
		if fnIsAuthExpired(status, env, ok) {
			s.mu.Lock()
			s.cfg.Token = ""
			s.lastErr = errFnMusicAuthExpired.Error()
			_ = s.saveConfigLocked()
			s.mu.Unlock()
			return status, raw, hdr, &FnMusicError{AuthExpired: true, Status: status, Code: env.Code, Msg: env.Msg}
		}
	}
	if binary {
		if status < 200 || status >= 300 {
			if ok {
				return status, raw, hdr, fnErrorFromResponse(status, env, ok)
			}
			return status, raw, hdr, fmt.Errorf("飞牛音乐请求失败（HTTP %d）", status)
		}
		return status, raw, hdr, nil
	}
	if !ok {
		if status >= 200 && status < 300 {
			return status, raw, hdr, nil
		}
		return status, raw, hdr, fmt.Errorf("飞牛音乐响应异常（HTTP %d）", status)
	}
	if err := fnErrorFromResponse(status, env, true); err != nil {
		return status, raw, hdr, err
	}
	return status, raw, hdr, nil
}

func (s *FnMusicService) callJSON(method, apiPath string, query url.Values, bodyObj any, out any) error {
	_, raw, _, err := s.doRequest(method, apiPath, query, bodyObj, false)
	if err != nil {
		return err
	}
	env, ok := fnParseEnvelope(raw)
	if !ok {
		return errors.New("飞牛音乐响应格式异常")
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("解析飞牛音乐响应失败: %w", err)
		}
	}
	return nil
}

type fnSysConfigData struct {
	ServerName    string `json:"serverName"`
	ServerVersion string `json:"serverVersion"`
}

type fnSysConfigResult struct {
	ServerName    string
	ServerVersion string
}

func (s *FnMusicService) SysConfig() (fnSysConfigResult, error) {
	var data fnSysConfigData
	if err := s.callJSON("GET", fnMusicAPIPrefix+"/sys/config", nil, nil, &data); err != nil {
		return fnSysConfigResult{}, err
	}
	return fnSysConfigResult{ServerName: data.ServerName, ServerVersion: data.ServerVersion}, nil
}

func fnListQuery(page, size int, extra map[string]string) url.Values {
	q := url.Values{}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if size > 0 {
		q.Set("size", strconv.Itoa(size))
	}
	for k, v := range extra {
		if v != "" {
			q.Set(k, v)
		}
	}
	return q
}

func (s *FnMusicService) fetchAllTrackRaw(apiPath string, extra map[string]string) ([]fnTrackRaw, error) {
	out := []fnTrackRaw{}
	for page := 1; page <= fnMaxPages; page++ {
		var data fnListData
		if err := s.callJSON("GET", fnMusicAPIPrefix+apiPath, fnListQuery(page, fnPageSize, extra), nil, &data); err != nil {
			return nil, err
		}
		list := []fnTrackRaw{}
		if len(data.List) > 0 && string(data.List) != "null" {
			if err := json.Unmarshal(data.List, &list); err != nil {
				return nil, err
			}
		}
		if len(list) == 0 {
			break
		}
		out = append(out, list...)
		if data.Total > 0 && len(out) >= data.Total {
			break
		}
		if data.Total <= 0 && len(list) < fnPageSize {
			break
		}
	}
	return out, nil
}

func (s *FnMusicService) pathToLocal(fnPath string) string {
	p := path.Clean(strings.TrimSpace(fnPath))
	if p == "." || p == "/" || strings.TrimSpace(fnPath) == "" {
		return ""
	}
	s.mu.Lock()
	pm := s.cfg.PathMap
	s.mu.Unlock()
	for localPrefix, fnPrefix := range pm {
		np := path.Clean(strings.TrimSpace(fnPrefix))
		if np == "" || np == "." {
			continue
		}
		if p == np {
			return path.Clean(localPrefix)
		}
		if strings.HasPrefix(p, np+"/") {
			return path.Join(path.Clean(localPrefix), strings.TrimPrefix(p, np+"/"))
		}
	}
	return p
}

func (s *FnMusicService) localToFn(localPath string) string {
	p := path.Clean(strings.TrimSpace(localPath))
	if p == "" {
		return ""
	}
	s.mu.Lock()
	pm := s.cfg.PathMap
	s.mu.Unlock()
	// Longest local prefix first for deterministic nested mappings.
	keys := make([]string, 0, len(pm))
	for k := range pm {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, localPrefix := range keys {
		np := path.Clean(strings.TrimSpace(localPrefix))
		if np == "" || np == "." {
			continue
		}
		if p == np {
			return path.Clean(pm[localPrefix])
		}
		if strings.HasPrefix(p, np+"/") {
			return path.Join(path.Clean(pm[localPrefix]), strings.TrimPrefix(p, np+"/"))
		}
	}
	return p
}

func fnCleanCoverID(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	idx := strings.IndexByte(v, '_')
	if idx <= 0 || idx >= len(v)-1 {
		return ""
	}
	for i := 0; i < idx; i++ {
		c := v[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return ""
		}
	}
	for i := idx + 1; i < len(v); i++ {
		c := v[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return ""
		}
	}
	return v
}

func fnSortOrder(extra string) map[string]string {
	if extra == "" {
		return nil
	}
	return map[string]string{"sort": extra}
}

func (s *FnMusicService) Favorites(force bool) ([]FnTrackInfo, error) {
	s.retryPendingIfIdle()
	now := time.Now()
	s.cacheMu.Lock()
	if !force && len(s.favorites) > 0 && now.Sub(s.favoritesAt) < 30*time.Second {
		out := append([]FnTrackInfo(nil), s.favorites...)
		s.cacheMu.Unlock()
		return out, nil
	}
	if !force && !s.favoritesAt.IsZero() && now.Sub(s.favoritesAt) < 30*time.Second {
		out := append([]FnTrackInfo(nil), s.favorites...)
		s.cacheMu.Unlock()
		return out, nil
	}
	s.cacheMu.Unlock()

	raws, err := s.fetchAllTrackRaw("/favorite-track/list", map[string]string{"sort": "favoriteAt,desc"})
	if err != nil {
		return nil, err
	}
	items := make([]FnTrackInfo, 0, len(raws))
	for _, raw := range raws {
		local := s.pathToLocal(raw.AudioSpec.Path)
		info := fnRawToTrack(raw, local)
		info.IsFavorite = true
		items = append(items, info)
	}
	s.cacheMu.Lock()
	s.favorites = append([]FnTrackInfo(nil), items...)
	s.favoritesAt = time.Now()
	s.cacheMu.Unlock()
	return items, nil
}

func (s *FnMusicService) invalidateFavorites() {
	s.cacheMu.Lock()
	s.favorites = nil
	s.favoritesAt = time.Time{}
	s.cacheMu.Unlock()
}

func (s *FnMusicService) ensureLibraryLocked(force bool) error {
	// Serialize library refreshes so concurrent imports don't all trigger a
	// full /track/list crawl at once when the cache is cold or expired.
	s.libraryLoadMu.Lock()
	defer s.libraryLoadMu.Unlock()
	now := time.Now()
	s.cacheMu.Lock()
	if !force && s.libraryByPath != nil && now.Sub(s.libraryAt) < 5*time.Minute {
		s.cacheMu.Unlock()
		return nil
	}
	s.cacheMu.Unlock()
	raws, err := s.fetchAllTrackRaw("/track/list", map[string]string{"sort": "createdAt,desc"})
	if err != nil {
		return err
	}
	byPath := map[string]FnTrackInfo{}
	byGUID := map[string]FnTrackInfo{}
	for _, raw := range raws {
		local := s.pathToLocal(raw.AudioSpec.Path)
		info := fnRawToTrack(raw, local)
		if info.GUID != "" {
			byGUID[info.GUID] = info
		}
		if local != "" {
			byPath[path.Clean(local)] = info
		}
	}
	s.cacheMu.Lock()
	s.libraryByPath = byPath
	s.libraryByGUID = byGUID
	s.libraryAt = time.Now()
	s.cacheMu.Unlock()
	return nil
}

func fnNormMatch(s string) string {
	return normKey(s)
}

func fnSearchScore(candidate FnTrackInfo, title, artist, album string, duration float64) int {
	score := 0
	ct := fnNormMatch(candidate.Title)
	qt := fnNormMatch(title)
	if ct != "" && qt != "" {
		if ct == qt {
			score += 6
		} else if strings.Contains(ct, qt) || strings.Contains(qt, ct) {
			score += 3
		} else {
			return 0
		}
	}
	ca := fnNormMatch(candidate.Artist)
	qa := fnNormMatch(artist)
	if ca != "" && qa != "" && (ca == qa || strings.Contains(ca, qa) || strings.Contains(qa, ca)) {
		score += 4
	}
	if album != "" && candidate.Album != "" && fnNormMatch(candidate.Album) == fnNormMatch(album) {
		score += 2
	}
	if duration > 0 && candidate.Duration > 0 {
		diff := duration - candidate.Duration
		if diff < 0 {
			diff = -diff
		}
		if diff <= 3 {
			score += 2
		} else if diff <= 10 {
			score += 1
		}
	}
	return score
}

// ResolveTrackPath maps a local song path to a Feiniu track GUID, using path
// matching first and metadata search as fallback.
func (s *FnMusicService) ResolveTrackPath(localPath string, title, artist, album string, duration float64) (FnTrackInfo, error) {
	localPath = path.Clean(strings.TrimSpace(localPath))
	if localPath == "" || localPath == "." {
		return FnTrackInfo{}, errors.New("歌曲路径为空")
	}
	// Fast path: recently loaded favorites.
	s.cacheMu.Lock()
	for _, t := range s.favorites {
		if t.LocalPath != "" && path.Clean(t.LocalPath) == localPath && t.GUID != "" {
			out := t
			s.cacheMu.Unlock()
			return out, nil
		}
	}
	s.cacheMu.Unlock()

	if err := s.ensureLibraryLocked(false); err != nil {
		return FnTrackInfo{}, err
	}
	s.cacheMu.Lock()
	if t, ok := s.libraryByPath[localPath]; ok && t.GUID != "" {
		s.cacheMu.Unlock()
		return t, nil
	}
	s.cacheMu.Unlock()

	// Fallback: metadata match against the already loaded library cache.
	// 路径前缀不一致（未配置 PathMap）时按标题/歌手/专辑/时长匹配，避免每次都强制刷新整库。
	q := strings.TrimSpace(strings.TrimSpace(title) + " " + strings.TrimSpace(artist))
	if strings.TrimSpace(title) == "" {
		base := path.Base(localPath)
		if idx := strings.LastIndex(base, "."); idx > 0 {
			base = base[:idx]
		}
		q = strings.TrimSpace(base + " " + strings.TrimSpace(artist))
	}
	if info, ok, err := s.matchLibraryByMeta(title, artist, album, duration); err != nil {
		return FnTrackInfo{}, err
	} else if ok {
		return info, nil
	}
	return s.searchTrackByMeta(q, title, artist, album, duration)
}

// matchLibraryByMeta scans the cached fnOS library for the best metadata match.
// 仅在缓存已有曲库时生效；相同最高分视为歧义并返回错误，与 searchTrackByMeta 语义一致。
func (s *FnMusicService) matchLibraryByMeta(title, artist, album string, duration float64) (FnTrackInfo, bool, error) {
	s.cacheMu.Lock()
	cands := make([]FnTrackInfo, 0, len(s.libraryByGUID))
	for _, t := range s.libraryByGUID {
		if t.GUID != "" {
			cands = append(cands, t)
		}
	}
	s.cacheMu.Unlock()
	if len(cands) == 0 {
		return FnTrackInfo{}, false, nil
	}
	type scored struct {
		info  FnTrackInfo
		score int
	}
	list := make([]scored, 0, 4)
	for _, info := range cands {
		sc := fnSearchScore(info, title, artist, album, duration)
		if sc >= 6 {
			list = append(list, scored{info: info, score: sc})
		}
	}
	if len(list) == 0 {
		return FnTrackInfo{}, false, nil
	}
	sort.Slice(list, func(i, j int) bool { return list[i].score > list[j].score })
	if len(list) > 1 && list[1].score == list[0].score {
		return FnTrackInfo{}, false, &FnMusicError{Msg: "找到多首同名飞牛曲目，无法自动匹配，请整理歌曲信息后重试"}
	}
	return list[0].info, true, nil
}

// searchTrackByMeta runs a /search/track query and returns the best metadata
// match. title/artist/album/duration feed fnSearchScore; only candidates
// scoring >= 6 pass, and equal top scores are rejected as ambiguous.
func (s *FnMusicService) searchTrackByMeta(query, title, artist, album string, duration float64) (FnTrackInfo, error) {
	query = strings.TrimSpace(strings.TrimSpace(query))
	if query == "" {
		return FnTrackInfo{}, errFnMusicTrackNotFound
	}
	var data fnListData
	if err := s.callJSON("GET", fnMusicAPIPrefix+"/search/track", url.Values{
		"q":    {query},
		"page": {"1"},
		"size": {"20"},
	}, nil, &data); err != nil {
		return FnTrackInfo{}, err
	}
	rawList := []fnTrackRaw{}
	if len(data.List) > 0 && string(data.List) != "null" {
		_ = json.Unmarshal(data.List, &rawList)
	}
	type scored struct {
		info  FnTrackInfo
		score int
	}
	list := []scored{}
	for _, raw := range rawList {
		local := s.pathToLocal(raw.AudioSpec.Path)
		info := fnRawToTrack(raw, local)
		if info.GUID == "" {
			continue
		}
		sc := fnSearchScore(info, title, artist, album, duration)
		if sc >= 6 {
			list = append(list, scored{info: info, score: sc})
		}
	}
	if len(list) == 0 {
		return FnTrackInfo{}, errFnMusicTrackNotFound
	}
	sort.Slice(list, func(i, j int) bool { return list[i].score > list[j].score })
	if len(list) > 1 && list[1].score == list[0].score {
		return FnTrackInfo{}, &FnMusicError{Msg: "找到多首同名飞牛曲目，无法自动匹配，请整理歌曲信息后重试"}
	}
	return list[0].info, nil
}

func (s *FnMusicService) SetFavorite(trackGUID string, on bool) error {
	trackGUID = strings.TrimSpace(trackGUID)
	if trackGUID == "" {
		return errors.New("缺少飞牛曲目 GUID")
	}
	apiPath := fnMusicAPIPrefix + "/favorite-track/delete"
	if on {
		apiPath = fnMusicAPIPrefix + "/favorite-track/create"
	}
	if err := s.callJSON("POST", apiPath, nil, map[string]string{"trackGUID": trackGUID}, nil); err != nil {
		return err
	}
	s.invalidateFavorites()
	return nil
}

// ClearFavorites 清空飞牛音乐收藏（逐条移除，单条失败不阻断其余条目）。
func (s *FnMusicService) ClearFavorites() (int, []string, error) {
	items, err := s.Favorites(true)
	if err != nil {
		return 0, nil, err
	}
	cleared := 0
	failed := make([]string, 0)
	for _, it := range items {
		guid := strings.TrimSpace(it.GUID)
		if guid == "" {
			continue
		}
		if err := s.SetFavorite(guid, false); err != nil {
			failed = append(failed, guid+": "+err.Error())
			continue
		}
		cleared++
	}
	s.invalidateFavorites()
	return cleared, failed, nil
}

func (s *FnMusicService) fetchPlaylistTracksRaw(guid string) ([]fnTrackRaw, error) {
	raw := []fnTrackRaw{}
	for page := 1; page <= fnMaxPages; page++ {
		var data fnListData
		q := url.Values{
			"playlistGUID": {guid},
			"page":         {strconv.Itoa(page)},
			"size":         {strconv.Itoa(fnPageSize)},
		}
		if err := s.callJSON("GET", fnMusicAPIPrefix+"/track/playlist-detail/list", q, nil, &data); err != nil {
			return nil, err
		}
		list := []fnTrackRaw{}
		if len(data.List) > 0 && string(data.List) != "null" {
			if err := json.Unmarshal(data.List, &list); err != nil {
				return nil, err
			}
		}
		if len(list) == 0 {
			break
		}
		raw = append(raw, list...)
		if data.Total > 0 && len(raw) >= data.Total {
			break
		}
		if data.Total <= 0 && len(list) < fnPageSize {
			break
		}
	}
	return raw, nil
}

func (s *FnMusicService) playlistTracks(guid string, force bool) ([]FnTrackInfo, error) {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return nil, errors.New("缺少歌单 GUID")
	}
	now := time.Now()
	s.cacheMu.Lock()
	if !force {
		if e, ok := s.playlistSongs[guid]; ok && now.Sub(e.at) < 2*time.Minute {
			out := append([]FnTrackInfo(nil), e.tracks...)
			s.cacheMu.Unlock()
			return out, nil
		}
	}
	s.cacheMu.Unlock()

	raws, err := s.fetchPlaylistTracksRaw(guid)
	if err != nil {
		return nil, err
	}
	tracks := make([]FnTrackInfo, 0, len(raws))
	for _, raw := range raws {
		local := s.pathToLocal(raw.AudioSpec.Path)
		info := fnRawToTrack(raw, local)
		// Playlist track lists sometimes lack isFavorite or cover; keep what API provides.
		tracks = append(tracks, info)
	}
	s.cacheMu.Lock()
	s.playlistSongs[guid] = fnPlaylistCacheEntry{tracks: append([]FnTrackInfo(nil), tracks...), at: time.Now()}
	s.cacheMu.Unlock()
	return tracks, nil
}

func fnFirstTrackCover(tracks []FnTrackInfo) string {
	for _, t := range tracks {
		if c := fnCleanCoverID(t.CoverID); c != "" {
			return c
		}
	}
	return ""
}

func (s *FnMusicService) invalidatePlaylists(guid string) {
	s.cacheMu.Lock()
	if guid == "" {
		s.playlists = nil
		s.playlistsAt = time.Time{}
		s.playlistSongs = map[string]fnPlaylistCacheEntry{}
	} else {
		delete(s.playlistSongs, guid)
		s.playlists = nil
		s.playlistsAt = time.Time{}
	}
	s.cacheMu.Unlock()
}

func (s *FnMusicService) Playlists(force bool) ([]FnPlaylistInfo, error) {
	s.retryPendingIfIdle()
	now := time.Now()
	s.cacheMu.Lock()
	if !force && s.playlists != nil && now.Sub(s.playlistsAt) < 30*time.Second {
		out := append([]FnPlaylistInfo(nil), s.playlists...)
		s.cacheMu.Unlock()
		return out, nil
	}
	s.cacheMu.Unlock()

	raws := []fnPlaylistRaw{}
	for page := 1; page <= fnMaxPages; page++ {
		var data fnListData
		if err := s.callJSON("GET", fnMusicAPIPrefix+"/playlist/list", fnListQuery(page, 200, nil), nil, &data); err != nil {
			return nil, err
		}
		list := []fnPlaylistRaw{}
		if len(data.List) > 0 && string(data.List) != "null" {
			if err := json.Unmarshal(data.List, &list); err != nil {
				return nil, err
			}
		}
		if len(list) == 0 {
			break
		}
		raws = append(raws, list...)
		if data.Total > 0 && len(raws) >= data.Total {
			break
		}
		if data.Total <= 0 && len(list) < 200 {
			break
		}
	}

	// Best-effort track counts from batch-detail.
	counts := map[string]int{}
	if len(raws) > 0 {
		guids := make([]string, 0, len(raws))
		for _, p := range raws {
			if p.GUID != "" {
				guids = append(guids, p.GUID)
			}
		}
		if len(guids) > 0 {
			// Chunk guids to avoid overly long query strings.
			for i := 0; i < len(guids); i += 100 {
				end := i + 100
				if end > len(guids) {
					end = len(guids)
				}
				var bd fnListData
				err := s.callJSON("GET", fnMusicAPIPrefix+"/playlist/batch-detail", url.Values{"guids": {strings.Join(guids[i:end], ",")}}, nil, &bd)
				if err != nil {
					break
				}
				items := []fnPlaylistRaw{}
				if len(bd.List) > 0 && string(bd.List) != "null" {
					_ = json.Unmarshal(bd.List, &items)
				}
				for _, it := range items {
					if it.GUID != "" && fnPlaylistCount(it.TrackCount) > 0 {
						counts[it.GUID] = fnPlaylistCount(it.TrackCount)
					}
				}
			}
		}
	}

	out := make([]FnPlaylistInfo, 0, len(raws))
	for _, p := range raws {
		// Playlist's own coverId is often an invalid bare GUID; always derive
		// the cover from the first song that has a valid cover.
		cover := ""
		if tracks, err := s.playlistTracks(p.GUID, false); err == nil {
			cover = fnFirstTrackCover(tracks)
		}
		count := fnPlaylistCount(p.TrackCount)
		if c, ok := counts[p.GUID]; ok && c > 0 {
			count = c
		}
		if count == 0 {
			s.cacheMu.Lock()
			if e, ok := s.playlistSongs[p.GUID]; ok {
				count = len(e.tracks)
			}
			s.cacheMu.Unlock()
		}
		out = append(out, FnPlaylistInfo{
			GUID:       p.GUID,
			Name:       p.Name,
			CoverID:    cover,
			TrackCount: count,
			CreatedAt:  p.CreatedAt,
			UpdatedAt:  p.UpdatedAt,
		})
	}
	s.cacheMu.Lock()
	s.playlists = append([]FnPlaylistInfo(nil), out...)
	s.playlistsAt = time.Now()
	s.cacheMu.Unlock()
	return out, nil
}

func (s *FnMusicService) PlaylistDetail(guid string) (FnPlaylistInfo, []FnTrackInfo, error) {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return FnPlaylistInfo{}, nil, errors.New("缺少歌单 GUID")
	}
	var raw fnPlaylistRaw
	if err := s.callJSON("GET", fnMusicAPIPrefix+"/playlist/detail", url.Values{"guid": {guid}}, nil, &raw); err != nil {
		return FnPlaylistInfo{}, nil, err
	}
	tracks, err := s.playlistTracks(guid, true)
	if err != nil {
		return FnPlaylistInfo{}, nil, err
	}
	cover := fnFirstTrackCover(tracks)
	return FnPlaylistInfo{
		GUID:       guid,
		Name:       raw.Name,
		CoverID:    cover,
		TrackCount: len(tracks),
		CreatedAt:  raw.CreatedAt,
		UpdatedAt:  raw.UpdatedAt,
	}, tracks, nil
}

func (s *FnMusicService) CreatePlaylist(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("歌单名称不能为空")
	}
	if err := s.callJSON("POST", fnMusicAPIPrefix+"/playlist/create", nil, map[string]string{"name": name}, nil); err != nil {
		return err
	}
	s.invalidatePlaylists("")
	return nil
}

func (s *FnMusicService) DeletePlaylist(guid string) error {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return errors.New("缺少歌单 GUID")
	}
	if err := s.callJSON("POST", fnMusicAPIPrefix+"/playlist/delete", nil, map[string]string{"guid": guid}, nil); err != nil {
		return err
	}
	s.invalidatePlaylists(guid)
	return nil
}

func (s *FnMusicService) AddPlaylistTracks(guid string, trackGUIDs []string) error {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return errors.New("缺少歌单 GUID")
	}
	seen := map[string]bool{}
	unique := []string{}
	for _, g := range trackGUIDs {
		g = strings.TrimSpace(g)
		if g != "" && !seen[g] {
			seen[g] = true
			unique = append(unique, g)
		}
	}
	if len(unique) == 0 {
		return errors.New("没有可添加的飞牛曲目")
	}
	for i := 0; i < len(unique); i += 100 {
		end := i + 100
		if end > len(unique) {
			end = len(unique)
		}
		body := map[string]any{"guid": guid, "trackGUIDs": unique[i:end]}
		if err := s.callJSON("POST", fnMusicAPIPrefix+"/playlist/add-track", nil, body, nil); err != nil {
			return err
		}
	}
	s.invalidatePlaylists(guid)
	return nil
}

func (s *FnMusicService) RemovePlaylistTracks(guid string, trackGUIDs []string) error {
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return errors.New("缺少歌单 GUID")
	}
	seen := map[string]bool{}
	unique := []string{}
	for _, g := range trackGUIDs {
		g = strings.TrimSpace(g)
		if g != "" && !seen[g] {
			seen[g] = true
			unique = append(unique, g)
		}
	}
	if len(unique) == 0 {
		return errors.New("缺少要移除的曲目 GUID")
	}
	for i := 0; i < len(unique); i += 100 {
		end := i + 100
		if end > len(unique) {
			end = len(unique)
		}
		body := map[string]any{"guid": guid, "trackGUIDs": unique[i:end]}
		if err := s.callJSON("POST", fnMusicAPIPrefix+"/playlist/remove-track", nil, body, nil); err != nil {
			return err
		}
	}
	s.invalidatePlaylists(guid)
	return nil
}

func (s *FnMusicService) Cover(coverID string, size int) ([]byte, string, error) {
	coverID = fnCleanCoverID(coverID)
	if coverID == "" {
		return nil, "", errors.New("无效的封面 ID")
	}
	if size <= 0 {
		size = 160
	}
	if size > 2000 {
		size = 2000
	}
	cacheKey := coverID + "@" + strconv.Itoa(size)
	s.cacheMu.Lock()
	if e, ok := s.covers[cacheKey]; ok {
		data := append([]byte(nil), e.data...)
		mime := e.mime
		s.cacheMu.Unlock()
		return data, mime, nil
	}
	s.cacheMu.Unlock()
	q := url.Values{"coverId": {coverID}, "size": {strconv.Itoa(size)}}
	_, raw, hdr, err := s.doRequest("GET", fnMusicAPIPrefix+"/static/cover", q, nil, true)
	if err != nil {
		return nil, "", err
	}
	mime := ""
	if hdr != nil {
		mime = strings.TrimSpace(strings.Split(hdr.Get("Content-Type"), ";")[0])
	}
	if mime == "" || strings.Contains(mime, "json") {
		mime = guessImageMime(raw)
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	s.cacheMu.Lock()
	if len(s.covers) > 500 {
		s.covers = map[string]fnCoverCacheEntry{}
	}
	s.covers[cacheKey] = fnCoverCacheEntry{data: append([]byte(nil), raw...), mime: mime}
	s.cacheMu.Unlock()
	return raw, mime, nil
}

func fnErrorStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var fe *FnMusicError
	if errors.As(err, &fe) {
		if fe.AuthExpired {
			return http.StatusUnauthorized
		}
		if fe.Code == 160001 || fe.Code == 100002 {
			return http.StatusBadRequest
		}
		if fe.Code == 100005 {
			return http.StatusNotFound
		}
	}
	if errors.Is(err, errFnMusicNotConfigured) {
		return http.StatusBadRequest
	}
	if errors.Is(err, errFnMusicTrackNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadGateway
}
