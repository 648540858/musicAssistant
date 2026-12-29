package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type MovePair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type Operation struct {
	ID      int64          `json:"id"`
	Type    string         `json:"type"`
	Time    int64          `json:"time"`
	Path    string         `json:"path"`
	NewPath string         `json:"new_path,omitempty"`
	Source  string         `json:"source,omitempty"`
	Before  *Tag           `json:"before,omitempty"`
	After   *Tag           `json:"after,omitempty"`
	Details map[string]any `json:"details,omitempty"`
	Undone  bool           `json:"undone"`
}

func openLibraryDB(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "library.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 15000; PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL;`); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateDB(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrateDB(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS songs (
			path TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			artist TEXT NOT NULL DEFAULT '',
			album TEXT NOT NULL DEFAULT '',
			year TEXT NOT NULL DEFAULT '',
			track TEXT NOT NULL DEFAULT '',
			disc TEXT NOT NULL DEFAULT '',
			lyrics TEXT NOT NULL DEFAULT '',
			has_cover INTEGER NOT NULL DEFAULT 0,
			has_lyrics INTEGER NOT NULL DEFAULT 0,
			duration REAL NOT NULL DEFAULT 0,
			size INTEGER NOT NULL DEFAULT 0,
			mtime INTEGER NOT NULL DEFAULT 0,
			format TEXT NOT NULL DEFAULT '',
			unknown_artist INTEGER NOT NULL DEFAULT 0,
			updated INTEGER NOT NULL DEFAULT 0,
			scrape_status TEXT NOT NULL DEFAULT '',
			cover_cache_key TEXT NOT NULL DEFAULT '',
			path_normalized TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_songs_artist ON songs(artist)`,
		`CREATE INDEX IF NOT EXISTS idx_songs_album ON songs(artist, album)`,
		`CREATE TABLE IF NOT EXISTS field_sources (
			path TEXT NOT NULL,
			field TEXT NOT NULL,
			source TEXT NOT NULL,
			updated INTEGER NOT NULL,
			PRIMARY KEY(path, field)
		)`,
		`CREATE TABLE IF NOT EXISTS operations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			time INTEGER NOT NULL,
			path TEXT NOT NULL DEFAULT '',
			new_path TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			before_json TEXT NOT NULL DEFAULT '',
			after_json TEXT NOT NULL DEFAULT '',
			details_json TEXT NOT NULL DEFAULT '',
			undone INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_ops_time ON operations(time)`,
		`CREATE TABLE IF NOT EXISTS artists (
			name TEXT PRIMARY KEY,
			song_count INTEGER NOT NULL,
			updated INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS albums (
			artist TEXT NOT NULL,
			album TEXT NOT NULL,
			year TEXT NOT NULL DEFAULT '',
			track_count INTEGER NOT NULL,
			updated INTEGER NOT NULL,
			PRIMARY KEY(artist, album)
		)`,
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS song_fingerprints (
			path TEXT PRIMARY KEY,
			mtime INTEGER NOT NULL DEFAULT 0,
			size INTEGER NOT NULL DEFAULT 0,
			fp_version INTEGER NOT NULL DEFAULT 0,
			algorithm INTEGER NOT NULL DEFAULT 0,
			frames INTEGER NOT NULL DEFAULT 0,
			duration REAL NOT NULL DEFAULT 0,
			data BLOB NOT NULL,
			updated INTEGER NOT NULL DEFAULT 0
		)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func dbUpsertSongTx(tx *sql.Tx, s Song) error {
	_, err := tx.Exec(`INSERT INTO songs (
		path,title,artist,album,year,track,disc,lyrics,has_cover,has_lyrics,duration,size,mtime,format,unknown_artist,updated,scrape_status,cover_cache_key,path_normalized
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(path) DO UPDATE SET
		title=excluded.title, artist=excluded.artist, album=excluded.album, year=excluded.year,
		track=excluded.track, disc=excluded.disc, lyrics=excluded.lyrics,
		has_cover=excluded.has_cover, has_lyrics=excluded.has_lyrics, duration=excluded.duration,
		size=excluded.size, mtime=excluded.mtime, format=excluded.format,
		unknown_artist=excluded.unknown_artist, updated=excluded.updated,
		scrape_status=excluded.scrape_status, cover_cache_key=excluded.cover_cache_key,
		path_normalized=excluded.path_normalized`,
		s.Path, s.Title, s.Artist, s.Album, s.Year, s.Track, s.Disc, s.Lyrics,
		boolInt(s.HasCover), boolInt(s.HasLyrics), s.Duration, s.Size, s.MTime,
		s.Format, boolInt(s.UnknownArtist), s.Updated, s.ScrapeStatus, s.CoverCacheKey, s.PathNormalized)
	return err
}

func dbUpsertSong(db *sql.DB, s Song) error {
	if db == nil {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := dbUpsertSongTx(tx, s); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func dbUpsertSongs(db *sql.DB, songs []Song) error {
	if db == nil || len(songs) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, s := range songs {
		if err := dbUpsertSongTx(tx, s); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func dbUpsertSongsWithSources(db *sql.DB, songs []Song, sources []map[string]string) error {
	if db == nil || len(songs) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	for i, s := range songs {
		if err := dbUpsertSongTx(tx, s); err != nil {
			tx.Rollback()
			return err
		}
		if i < len(sources) && sources[i] != nil {
			if _, err := tx.Exec(`DELETE FROM field_sources WHERE path=?`, s.Path); err != nil {
				tx.Rollback()
				return err
			}
			for field, src := range sources[i] {
				if src == "" {
					continue
				}
				if _, err := tx.Exec(`INSERT INTO field_sources(path, field, source, updated) VALUES(?,?,?,?)`, s.Path, field, src, now); err != nil {
					tx.Rollback()
					return err
				}
			}
		}
	}
	return tx.Commit()
}

func dbDeleteSongs(db *sql.DB, paths []string) error {
	if db == nil || len(paths) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, p := range paths {
		if _, err := tx.Exec(`DELETE FROM songs WHERE path=?`, p); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(`DELETE FROM field_sources WHERE path=?`, p); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(`DELETE FROM song_fingerprints WHERE path=?`, p); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func scanSongRow(rows *sql.Rows) (Song, error) {
	var s Song
	var hasCover, hasLyrics, unknown int
	err := rows.Scan(&s.Path, &s.Title, &s.Artist, &s.Album, &s.Year, &s.Track, &s.Disc,
		&s.Lyrics, &hasCover, &hasLyrics, &s.Duration, &s.Size, &s.MTime, &s.Format,
		&unknown, &s.Updated, &s.ScrapeStatus, &s.CoverCacheKey, &s.PathNormalized)
	s.HasCover = hasCover != 0
	s.HasLyrics = hasLyrics != 0
	s.UnknownArtist = unknown != 0
	return s, err
}

func dbLoadSongs(db *sql.DB) (map[string]Song, error) {
	out := map[string]Song{}
	rows, err := db.Query(`SELECT path,title,artist,album,year,track,disc,lyrics,has_cover,has_lyrics,duration,size,mtime,format,unknown_artist,updated,scrape_status,cover_cache_key,path_normalized FROM songs ORDER BY path`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		s, err := scanSongRow(rows)
		if err != nil {
			return out, err
		}
		out[s.Path] = s
	}
	return out, rows.Err()
}

func dbSetMeta(db *sql.DB, key, value string) error {
	_, err := db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func dbGetMeta(db *sql.DB, key string) string {
	var v string
	_ = db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	return v
}

func dbSaveRoots(db *sql.DB, roots []string) error {
	b, err := json.Marshal(roots)
	if err != nil {
		return err
	}
	return dbSetMeta(db, "roots", string(b))
}

func dbLoadRoots(db *sql.DB) []string {
	var roots []string
	v := dbGetMeta(db, "roots")
	if v != "" {
		_ = json.Unmarshal([]byte(v), &roots)
	}
	if roots == nil {
		roots = []string{}
	}
	return roots
}

func dbSyncCatalog(db *sql.DB, updated int64) error {
	if db == nil {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM artists`); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`DELETE FROM albums`); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`INSERT INTO artists(name, song_count, updated)
		SELECT CASE WHEN TRIM(artist)='' THEN '未知歌手' ELSE artist END, COUNT(*), ?
		FROM songs GROUP BY 1`, updated); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`INSERT INTO albums(artist, album, year, track_count, updated)
		SELECT CASE WHEN TRIM(artist)='' THEN '未知歌手' ELSE artist END,
		       CASE WHEN TRIM(album)='' THEN '未知专辑' ELSE album END,
		       COALESCE(MAX(year),''), COUNT(*), ?
		FROM songs GROUP BY 1,2`, updated); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func dbReplaceFieldSources(db *sql.DB, path string, sources map[string]string) error {
	if db == nil {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM field_sources WHERE path=?`, path); err != nil {
		tx.Rollback()
		return err
	}
	now := time.Now().Unix()
	for field, src := range sources {
		if src == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO field_sources(path, field, source, updated) VALUES(?,?,?,?)`, path, field, src, now); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func dbSetFieldSources(db *sql.DB, path string, sources map[string]string) error {
	if db == nil || len(sources) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	for field, src := range sources {
		if src == "" {
			if _, err := tx.Exec(`DELETE FROM field_sources WHERE path=? AND field=?`, path, field); err != nil {
				tx.Rollback()
				return err
			}
			continue
		}
		if _, err := tx.Exec(`INSERT INTO field_sources(path, field, source, updated) VALUES(?,?,?,?)
			ON CONFLICT(path, field) DO UPDATE SET source=excluded.source, updated=excluded.updated`, path, field, src, now); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func dbLoadAllFieldSources(db *sql.DB) map[string]map[string]string {
	out := map[string]map[string]string{}
	if db == nil {
		return out
	}
	rows, err := db.Query(`SELECT path, field, source FROM field_sources`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p, f, src string
		if rows.Scan(&p, &f, &src) != nil {
			continue
		}
		m := out[p]
		if m == nil {
			m = map[string]string{}
			out[p] = m
		}
		m[f] = src
	}
	return out
}

func dbGetFieldSources(db *sql.DB, path string) map[string]string {
	out := map[string]string{}
	if db == nil {
		return out
	}
	rows, err := db.Query(`SELECT field, source FROM field_sources WHERE path=?`, path)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var f, src string
		if rows.Scan(&f, &src) == nil {
			out[f] = src
		}
	}
	return out
}

func dbMoveSongs(db *sql.DB, moves []MovePair) error {
	if db == nil || len(moves) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, mv := range moves {
		newNorm := filepath.Clean(mv.To)
		if _, err := tx.Exec(`UPDATE songs SET path=?, path_normalized=? WHERE path=?`, mv.To, newNorm, mv.From); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(`UPDATE field_sources SET path=? WHERE path=?`, mv.To, mv.From); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func dbRecordOperation(db *sql.DB, op Operation) (int64, error) {
	if db == nil {
		return 0, nil
	}
	if op.Time == 0 {
		op.Time = time.Now().Unix()
	}
	before, _ := json.Marshal(op.Before)
	after, _ := json.Marshal(op.After)
	details, _ := json.Marshal(op.Details)
	res, err := db.Exec(`INSERT INTO operations(type,time,path,new_path,source,before_json,after_json,details_json,undone)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		op.Type, op.Time, op.Path, op.NewPath, op.Source, string(before), string(after), string(details), boolInt(op.Undone))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func scanOperation(rows *sql.Rows) (Operation, error) {
	var op Operation
	var before, after, details string
	var undone int
	err := rows.Scan(&op.ID, &op.Type, &op.Time, &op.Path, &op.NewPath, &op.Source, &before, &after, &details, &undone)
	op.Undone = undone != 0
	if err != nil {
		return op, err
	}
	if before != "" && before != "null" {
		var t Tag
		if json.Unmarshal([]byte(before), &t) == nil {
			op.Before = &t
		}
	}
	if after != "" && after != "null" {
		var t Tag
		if json.Unmarshal([]byte(after), &t) == nil {
			op.After = &t
		}
	}
	if details != "" && details != "null" {
		_ = json.Unmarshal([]byte(details), &op.Details)
	}
	return op, nil
}

const opCols = `id,type,time,path,new_path,source,before_json,after_json,details_json,undone`

func dbListOperations(db *sql.DB, limit int) ([]Operation, error) {
	return dbListOperationsPaged(db, limit, 0)
}

// dbListOperationsPaged 按页取操作记录（最新在前），供历史弹窗增量加载使用。
func dbListOperationsPaged(db *sql.DB, limit, offset int) ([]Operation, error) {
	out := []Operation{}
	if db == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := db.Query(`SELECT `+opCols+` FROM operations ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		op, err := scanOperation(rows)
		if err != nil {
			return out, err
		}
		out = append(out, op)
	}
	return out, rows.Err()
}

func dbGetOperation(db *sql.DB, id int64) (*Operation, error) {
	rows, err := db.Query(`SELECT `+opCols+` FROM operations WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, sql.ErrNoRows
	}
	op, err := scanOperation(rows)
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func dbMarkOperationUndone(db *sql.DB, id int64) error {
	_, err := db.Exec(`UPDATE operations SET undone=1 WHERE id=?`, id)
	return err
}

func dbCountOperations(db *sql.DB) (int, error) {
	var n int
	if db == nil {
		return 0, nil
	}
	err := db.QueryRow(`SELECT COUNT(*) FROM operations`).Scan(&n)
	return n, err
}

// dbDeleteOperationsBefore 删除早于 cutoff 的操作记录，返回删除条数。
func dbDeleteOperationsBefore(db *sql.DB, cutoff int64) (int64, error) {
	if db == nil {
		return 0, nil
	}
	res, err := db.Exec(`DELETE FROM operations WHERE time < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// dbDeleteAllOperations 清空全部操作记录，返回删除条数。
func dbDeleteAllOperations(db *sql.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	res, err := db.Exec(`DELETE FROM operations`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func dbLatestUndoableOperation(db *sql.DB) (*Operation, error) {
	rows, err := db.Query(`SELECT ` + opCols + ` FROM operations WHERE undone=0 ORDER BY id DESC LIMIT 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, sql.ErrNoRows
	}
	op, err := scanOperation(rows)
	if err != nil {
		return nil, err
	}
	return &op, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var _ = fmt.Sprintf
var _ = strings.TrimSpace
