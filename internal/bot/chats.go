package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// DefaultMaxRecentChats is the maximum number of non-overridden recent chats
// retained by ChatTracker before oldest entries are evicted.
const DefaultMaxRecentChats = 200

// ChatEntry describes one recently observed WhatsApp chat.
type ChatEntry struct {
	// Key is the canonical config key (matching config.Transcription.Chats),
	// e.g. "393331111111@s.whatsapp.net" or "120363000001@g.us".
	Key string `json:"key"`
	// JID is the most recently observed non-AD JID string for this chat.
	JID string `json:"jid,omitempty"`
	// AltKeys holds any equivalent address forms observed for this chat (such
	// as its LID form when Key is a phone-number JID), excluding Key itself.
	AltKeys []string `json:"alt_keys,omitempty"`
	// Name is the last non-empty human display name observed for the chat.
	Name string `json:"name,omitempty"`
	// IsGroup reports whether this chat is a group chat.
	IsGroup bool `json:"is_group,omitempty"`
	// LastSeen is the timestamp of the most recent observed activity.
	LastSeen time.Time `json:"last_seen"`
}

// AllKeys returns the canonical key followed by any alternate keys, without
// duplicates.
func (e ChatEntry) AllKeys() []string {
	if e.Key == "" {
		return nil
	}
	out := make([]string, 0, 1+len(e.AltKeys))
	out = append(out, e.Key)
	for _, k := range e.AltKeys {
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// MatchesKey reports whether key matches the entry's canonical key or any of
// its alternate keys.
func (e ChatEntry) MatchesKey(key string) bool {
	if key == "" {
		return false
	}
	return e.Key == key || slices.Contains(e.AltKeys, key)
}

// DisplayName returns the chat's human name when known, falling back cleanly
// to a phone number ("+<digits>") for direct chats or the canonical key.
func (e ChatEntry) DisplayName() string {
	if name := strings.TrimSpace(e.Name); name != "" {
		return name
	}
	if jid, err := types.ParseJID(e.Key); err == nil {
		if jid.Server == types.DefaultUserServer && jid.User != "" {
			return "+" + jid.User
		}
	}
	return e.Key
}

func (e ChatEntry) clone() ChatEntry {
	e.AltKeys = slices.Clone(e.AltKeys)
	return e
}

type persistedChats struct {
	Chats []ChatEntry `json:"chats"`
}

// ChatTracker records recently seen chats in memory and optionally persists
// them atomically to a JSON file. All methods are safe for concurrent use.
type ChatTracker struct {
	mu         sync.Mutex
	path       string
	entries    map[string]ChatEntry // canonical key -> entry
	maxEntries int
	protected  func() map[string]bool
	now        func() time.Time
	log        *slog.Logger
}

// NewChatTracker creates an in-memory ChatTracker with no persistence path.
func NewChatTracker() *ChatTracker {
	return NewChatTrackerAt("")
}

// NewChatTrackerAt creates an empty ChatTracker that persists to path when
// non-empty.
func NewChatTrackerAt(path string) *ChatTracker {
	return &ChatTracker{
		path:       path,
		entries:    map[string]ChatEntry{},
		maxEntries: DefaultMaxRecentChats,
		now:        time.Now,
	}
}

// OpenChatTracker loads persisted chats from path (when non-empty), starting
// empty when the file does not exist yet.
func OpenChatTracker(path string) (*ChatTracker, error) {
	t := NewChatTrackerAt(path)
	if path == "" {
		return t, nil
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return t, nil
	case err != nil:
		return nil, err
	}
	var pc persistedChats
	if err := json.Unmarshal(data, &pc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, e := range pc.Chats {
		e.Key = strings.TrimSpace(e.Key)
		if e.Key == "" {
			continue
		}
		e.JID = strings.TrimSpace(e.JID)
		if e.JID == "" {
			e.JID = e.Key
		}
		e.Name = strings.TrimSpace(e.Name)
		e.AltKeys = normalizeAltKeys(e.Key, e.AltKeys)
		t.entries[e.Key] = e
	}
	return t, nil
}

// SetProtected sets a callback returning chat keys (such as manual overrides
// in config.Transcription.Chats) that must not be evicted when pruning.
func (t *ChatTracker) SetProtected(fn func() map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.protected = fn
}

// SetMaxEntries overrides the maximum number of retained non-protected chats.
func (t *ChatTracker) SetMaxEntries(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n > 0 {
		t.maxEntries = n
	}
}

// SetNow sets the clock used when Record receives a zero LastSeen timestamp.
func (t *ChatTracker) SetNow(fn func() time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if fn != nil {
		t.now = fn
	}
}

// SetLog sets the logger used to report persistence failures.
func (t *ChatTracker) SetLog(log *slog.Logger) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.log = log
}

func (t *ChatTracker) logger() *slog.Logger {
	if t.log != nil {
		return t.log
	}
	return slog.Default()
}

func (t *ChatTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// Record inserts or updates a seen chat, merging alternate address forms
// (phone-number <-> LID) so each chat appears once, preserving non-empty
// display names, pruning oldest non-protected entries past the cap, and
// persisting atomically when configured with a path.
func (t *ChatTracker) Record(e ChatEntry) {
	e.Key = strings.TrimSpace(e.Key)
	if e.Key == "" {
		return
	}
	e.JID = strings.TrimSpace(e.JID)
	if e.JID == "" {
		e.JID = e.Key
	}
	e.Name = strings.TrimSpace(e.Name)
	e.AltKeys = normalizeAltKeys(e.Key, e.AltKeys)
	if e.LastSeen.IsZero() {
		e.LastSeen = t.clock()
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	// Determine canonical key: if the incoming key is a LID and an existing
	// non-LID entry already tracks it as an alt key, keep the non-LID key as
	// canonical so we do not downgrade a known phone-number chat to a LID.
	canonKey := e.Key
	if isLIDKey(canonKey) {
		if _, direct := t.entries[canonKey]; !direct {
			for k, existing := range t.entries {
				if !isLIDKey(k) && slices.Contains(existing.AltKeys, canonKey) {
					canonKey = k
					break
				}
			}
		}
	}

	// Find every existing entry overlapping with canonKey, e.Key, or e.AltKeys.
	allIncoming := make([]string, 0, 2+len(e.AltKeys))
	allIncoming = append(allIncoming, canonKey)
	if e.Key != canonKey {
		allIncoming = append(allIncoming, e.Key)
	}
	allIncoming = append(allIncoming, e.AltKeys...)

	var matchedKeys []string
	for k, existing := range t.entries {
		if overlaps(existing, allIncoming) {
			matchedKeys = append(matchedKeys, k)
		}
	}
	sort.Strings(matchedKeys)

	prev, hadExact := t.entries[canonKey]
	merged := ChatEntry{
		Key:      canonKey,
		JID:      e.JID,
		Name:     e.Name,
		IsGroup:  e.IsGroup || isGroupKey(canonKey),
		LastSeen: e.LastSeen,
	}
	var altSet []string
	if e.Key != canonKey {
		altSet = append(altSet, e.Key)
	}
	altSet = append(altSet, e.AltKeys...)

	for _, k := range matchedKeys {
		ex := t.entries[k]
		if k != canonKey {
			altSet = append(altSet, k)
		}
		altSet = append(altSet, ex.AltKeys...)
		if merged.Name == "" && ex.Name != "" {
			merged.Name = ex.Name
		}
		if merged.JID == "" && ex.JID != "" {
			merged.JID = ex.JID
		}
		if ex.IsGroup {
			merged.IsGroup = true
		}
		if ex.LastSeen.After(merged.LastSeen) {
			merged.LastSeen = ex.LastSeen
		}
	}
	merged.AltKeys = normalizeAltKeys(canonKey, altSet)

	// Skip write if nothing actually changed.
	if hadExact && len(matchedKeys) == 1 && matchedKeys[0] == canonKey && entriesEqual(prev, merged) {
		return
	}

	for _, k := range matchedKeys {
		if k != canonKey {
			delete(t.entries, k)
		}
	}
	t.entries[canonKey] = merged

	t.pruneLocked()
	t.saveLocked()
}

// HasKey reports whether key matches any tracked chat (canonical or alt key).
func (t *ChatTracker) HasKey(key string) bool {
	if key == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.entries[key]; ok {
		return true
	}
	for _, e := range t.entries {
		if slices.Contains(e.AltKeys, key) {
			return true
		}
	}
	return false
}

// Get looks up the first tracked chat matching any of keys.
func (t *ChatTracker) Get(keys ...string) (ChatEntry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		if k == "" {
			continue
		}
		if e, ok := t.entries[k]; ok {
			return e.clone(), true
		}
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		for _, e := range t.entries {
			if slices.Contains(e.AltKeys, k) {
				return e.clone(), true
			}
		}
	}
	return ChatEntry{}, false
}

// NameFor returns the stored display name for any of keys, or "" if unknown.
func (t *ChatTracker) NameFor(keys ...string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		if k == "" {
			continue
		}
		if e, ok := t.entries[k]; ok && e.Name != "" {
			return e.Name
		}
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		for _, e := range t.entries {
			if slices.Contains(e.AltKeys, k) && e.Name != "" {
				return e.Name
			}
		}
	}
	return ""
}

// Recent returns tracked chats ordered by LastSeen descending (tie-broken by
// canonical Key ascending). When limit > 0, at most limit entries are returned.
func (t *ChatTracker) Recent(limit int) []ChatEntry {
	t.mu.Lock()
	out := t.sortedLocked()
	t.mu.Unlock()
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Reset clears all tracked chats from memory and deletes the persisted file.
func (t *ChatTracker) Reset() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.path != "" {
		if err := os.Remove(t.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	t.entries = map[string]ChatEntry{}
	return nil
}

func (t *ChatTracker) sortedLocked() []ChatEntry {
	out := make([]ChatEntry, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, e.clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (t *ChatTracker) pruneLocked() {
	if t.maxEntries <= 0 || len(t.entries) <= t.maxEntries {
		return
	}
	var protected map[string]bool
	if t.protected != nil {
		protected = t.protected()
	}
	var evictable []ChatEntry
	for _, e := range t.entries {
		if isProtectedEntry(e, protected) {
			continue
		}
		evictable = append(evictable, e)
	}
	if len(evictable) == 0 {
		return
	}
	// Oldest first; tie-break by Key for determinism.
	sort.Slice(evictable, func(i, j int) bool {
		if !evictable[i].LastSeen.Equal(evictable[j].LastSeen) {
			return evictable[i].LastSeen.Before(evictable[j].LastSeen)
		}
		return evictable[i].Key < evictable[j].Key
	})
	need := len(t.entries) - t.maxEntries
	for i := 0; i < len(evictable) && need > 0; i++ {
		delete(t.entries, evictable[i].Key)
		need--
	}
}

func (t *ChatTracker) saveLocked() {
	if t.path == "" {
		return
	}
	snap := persistedChats{Chats: t.sortedLocked()}
	if err := writeChatsAtomic(t.path, snap); err != nil {
		t.logger().Error("saving recent chats failed", "err", err)
	}
}

func writeChatsAtomic(path string, pc persistedChats) error {
	data, err := json.MarshalIndent(pc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".chats-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func isProtectedEntry(e ChatEntry, protected map[string]bool) bool {
	if len(protected) == 0 {
		return false
	}
	if _, ok := protected[e.Key]; ok {
		return true
	}
	for _, k := range e.AltKeys {
		if _, ok := protected[k]; ok {
			return true
		}
	}
	return false
}

func normalizeAltKeys(canonKey string, keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || k == canonKey || slices.Contains(out, k) {
			continue
		}
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func overlaps(e ChatEntry, keys []string) bool {
	for _, k := range keys {
		if e.MatchesKey(k) {
			return true
		}
	}
	return false
}

func entriesEqual(a, b ChatEntry) bool {
	return a.Key == b.Key &&
		a.JID == b.JID &&
		a.Name == b.Name &&
		a.IsGroup == b.IsGroup &&
		a.LastSeen.Equal(b.LastSeen) &&
		slices.Equal(a.AltKeys, b.AltKeys)
}

func isLIDKey(k string) bool {
	return strings.HasSuffix(k, "@"+types.HiddenUserServer)
}

func isGroupKey(k string) bool {
	return strings.HasSuffix(k, "@"+types.GroupServer)
}
