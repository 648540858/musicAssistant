package main

import (
	"encoding/json"
	"os"
	"path"
	"strings"
	"time"
)

// fnMovedTrack records a single file move performed by 文件整理 so that
// 飞牛音乐 playlist/favorite references can be reconciled afterwards.
type fnMovedTrack struct {
	OldLocal string  `json:"old"`
	NewLocal string  `json:"new"`
	Title    string  `json:"title,omitempty"`
	Artist   string  `json:"artist,omitempty"`
	Album    string  `json:"album,omitempty"`
	Duration float64 `json:"duration,omitempty"`
}

// fnPendingMax caps the persisted pending-migration list.
const fnPendingMax = 200

func fnTrackKey(m fnMovedTrack) string {
	k := path.Clean(strings.TrimSpace(m.NewLocal))
	if k == "" {
		k = path.Clean(strings.TrimSpace(m.OldLocal))
	}
	return k
}

// mergePendingTracks dedupes by destination path and caps the list size.
func mergePendingTracks(existing, extra []fnMovedTrack) []fnMovedTrack {
	seen := map[string]bool{}
	out := make([]fnMovedTrack, 0, len(existing)+len(extra))
	for _, lists := range [][]fnMovedTrack{existing, extra} {
		for _, m := range lists {
			k := fnTrackKey(m)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, m)
		}
	}
	if len(out) > fnPendingMax {
		out = out[len(out)-fnPendingMax:]
	}
	return out
}

func (s *FnMusicService) loadPending() []fnMovedTrack {
	if s.pendingPath == "" {
		return nil
	}
	b, err := os.ReadFile(s.pendingPath)
	if err != nil {
		return nil
	}
	var out []fnMovedTrack
	if json.Unmarshal(b, &out) == nil {
		return out
	}
	return nil
}

func (s *FnMusicService) savePending() {
	if s.pendingPath == "" {
		return
	}
	s.pendingMu.Lock()
	snapshot := append([]fnMovedTrack(nil), s.pending...)
	s.pendingMu.Unlock()
	if len(snapshot) == 0 {
		os.Remove(s.pendingPath)
		return
	}
	b, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return
	}
	tmp := s.pendingPath + ".tmp"
	if os.WriteFile(tmp, b, 0600) == nil {
		os.Rename(tmp, s.pendingPath)
	}
}

// SyncMovedTracks reconciles 飞牛音乐 playlist/favorite references for tracks
// that 文件整理 just moved. It is best-effort and never blocks the caller:
// references whose new location 飞牛 has not indexed yet are kept in a pending
// list and retried when playlists/favorites are next viewed (retryPendingIfIdle).
func (s *FnMusicService) SyncMovedTracks(moved []fnMovedTrack) {
	if s == nil || !s.IsConfigured() || len(moved) == 0 {
		return
	}
	s.pendingMu.Lock()
	if s.migrating {
		// Another migration is in flight; queue these for a later retry.
		s.pending = mergePendingTracks(s.pending, moved)
		s.pendingMu.Unlock()
		s.savePending()
		return
	}
	s.migrating = true
	s.pendingMu.Unlock()

	remaining := s.migrateMoved(moved)
	s.pendingMu.Lock()
	s.pending = mergePendingTracks(s.pending, remaining)
	s.migrating = false
	s.pendingMu.Unlock()
	s.savePending()
}

// retryPendingIfIdle re-attempts migrations queued earlier (typically because
// 飞牛 had not re-scanned the moved files yet). Called when playlists or
// favorites are viewed; guarded so it never runs while another migration is
// in flight, which also prevents re-entrant recursion through Favorites/Playlists.
func (s *FnMusicService) retryPendingIfIdle() {
	if s == nil || !s.IsConfigured() {
		return
	}
	s.pendingMu.Lock()
	if s.migrating || len(s.pending) == 0 {
		s.pendingMu.Unlock()
		return
	}
	// Throttle view-triggered retries so an auto-refreshing client cannot cause
	// a storm of 飞牛 API calls while 飞牛 has not re-scanned the moved files.
	if !s.pendingAt.IsZero() && time.Since(s.pendingAt) < 30*time.Second {
		s.pendingMu.Unlock()
		return
	}
	s.pendingAt = time.Now()
	s.migrating = true
	batch := append([]fnMovedTrack(nil), s.pending...)
	s.pending = nil
	s.pendingMu.Unlock()

	remaining := s.migrateMoved(batch)
	s.pendingMu.Lock()
	s.pending = remaining
	s.migrating = false
	s.pendingMu.Unlock()
	s.savePending()
}

// migrateMoved reconciles playlist/favorite references for the given moved
// tracks and returns the ones that could not be resolved yet (kept for retry).
func (s *FnMusicService) migrateMoved(moves []fnMovedTrack) []fnMovedTrack {
	if len(moves) == 0 {
		return nil
	}
	byOld := map[string]fnMovedTrack{}
	for _, m := range moves {
		if k := path.Clean(strings.TrimSpace(m.OldLocal)); k != "" && strings.TrimSpace(m.NewLocal) != "" {
			byOld[k] = m
		}
	}
	var remaining []fnMovedTrack
	seen := map[string]bool{}
	addPending := func(m fnMovedTrack) {
		k := fnTrackKey(m)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		remaining = append(remaining, m)
	}

	// Favorites: swap the old reference for the track at its new location.
	if favs, err := s.Favorites(true); err == nil {
		for _, f := range favs {
			mt, ok := byOld[path.Clean(strings.TrimSpace(f.LocalPath))]
			if !ok || strings.TrimSpace(f.GUID) == "" {
				continue
			}
			cur, ok := s.resolveMovedTrack(mt)
			if !ok {
				addPending(mt)
				continue
			}
			if cur.GUID != f.GUID {
				if e1 := s.SetFavorite(f.GUID, false); e1 == nil {
					if e2 := s.SetFavorite(cur.GUID, true); e2 == nil {
						s.invalidateFavorites()
						logApp("飞牛音乐收藏已更新到新位置: %s → %s", mt.OldLocal, mt.NewLocal)
						continue
					}
				}
				addPending(mt)
			}
			// Same GUID: 飞牛 refreshes the path on its next scan; nothing to do.
		}
	}

	// Playlists: swap the old reference in every playlist that contains it.
	if plists, err := s.Playlists(true); err == nil {
		for _, pl := range plists {
			_, tracks, err := s.PlaylistDetail(pl.GUID)
			if err != nil {
				continue
			}
			for _, t := range tracks {
				mt, ok := byOld[path.Clean(strings.TrimSpace(t.LocalPath))]
				if !ok || strings.TrimSpace(t.GUID) == "" {
					continue
				}
				cur, ok := s.resolveMovedTrack(mt)
				if !ok {
					addPending(mt)
					continue
				}
				if cur.GUID != t.GUID {
					if e1 := s.RemovePlaylistTracks(pl.GUID, []string{t.GUID}); e1 == nil {
						if e2 := s.AddPlaylistTracks(pl.GUID, []string{cur.GUID}); e2 == nil {
							s.invalidatePlaylists(pl.GUID)
							logApp("飞牛音乐歌单「%s」已更新到新位置: %s → %s", pl.Name, mt.OldLocal, mt.NewLocal)
							continue
						}
					}
					addPending(mt)
				}
			}
		}
	}
	return remaining
}

// resolveMovedTrack finds the track's current 飞牛 entry at its NEW path. It
// only succeeds once 飞牛 has indexed the new location; otherwise the
// metadata-search fallback would return the stale old-path entry, so the move
// stays pending until 飞牛 catches up.
func (s *FnMusicService) resolveMovedTrack(m fnMovedTrack) (FnTrackInfo, bool) {
	cur, err := s.ResolveTrackPath(m.NewLocal, m.Title, m.Artist, m.Album, m.Duration)
	if err != nil || strings.TrimSpace(cur.GUID) == "" {
		return FnTrackInfo{}, false
	}
	if path.Clean(strings.TrimSpace(cur.LocalPath)) != path.Clean(strings.TrimSpace(m.NewLocal)) {
		return FnTrackInfo{}, false
	}
	return cur, true
}
