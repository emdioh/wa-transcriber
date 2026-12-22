package bot

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/emdioh/wa-transcriber/internal/config"
)

// DefaultMaxTranscripts is the maximum number of recent transcriptions kept by
// TranscriptStore before oldest entries are evicted.
const DefaultMaxTranscripts = 100

// TranscriptEntry is one completed voice-note transcription recorded for the
// web UI recent transcriptions view.
type TranscriptEntry struct {
	ID         string    `json:"id"`
	Timestamp  time.Time `json:"timestamp"`
	ChatKey    string    `json:"chat_key"`
	ChatName   string    `json:"chat_name,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	SenderJID  string    `json:"sender_jid,omitempty"`
	Text       string    `json:"text"`
	Delivery   string    `json:"delivery"`
	OnDemand   bool      `json:"on_demand,omitempty"`
}

// DisplayChat returns the human chat name when known, falling back to a phone
// number ("+<digits>") for direct chats or ChatKey.
func (e TranscriptEntry) DisplayChat() string {
	if name := strings.TrimSpace(e.ChatName); name != "" {
		return name
	}
	return formatJIDDisplay(e.ChatKey)
}

// DisplaySender returns the human sender name when known, falling back to a
// phone number ("+<digits>") or SenderJID.
func (e TranscriptEntry) DisplaySender() string {
	if name := strings.TrimSpace(e.SenderName); name != "" {
		return name
	}
	return formatJIDDisplay(e.SenderJID)
}

func formatJIDDisplay(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if jid, err := types.ParseJID(s); err == nil {
		if jid.Server == types.DefaultUserServer && jid.User != "" {
			return "+" + jid.User
		}
	}
	return s
}

type persistedTranscripts struct {
	Transcripts []TranscriptEntry `json:"transcripts"`
}

// TranscriptStore records recent completed transcriptions in memory (newest
// first) and optionally persists them atomically to a JSON file. All methods
// are safe for concurrent use.
type TranscriptStore struct {
	mu         sync.Mutex
	path       string
	entries    []TranscriptEntry // newest first
	maxEntries int
	now        func() time.Time
	log        *slog.Logger
}

// NewTranscriptStore creates an in-memory TranscriptStore with no persistence path.
func NewTranscriptStore() *TranscriptStore {
	return NewTranscriptStoreAt("")
}

// NewTranscriptStoreAt creates an empty TranscriptStore that persists to path
// when non-empty.
func NewTranscriptStoreAt(path string) *TranscriptStore {
	return &TranscriptStore{
		path:       path,
		maxEntries: DefaultMaxTranscripts,
		now:        time.Now,
	}
}

// OpenTranscriptStore loads persisted transcriptions from path (when non-empty),
// starting empty when the file does not exist yet.
func OpenTranscriptStore(path string) (*TranscriptStore, error) {
	s := NewTranscriptStoreAt(path)
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	var pt persistedTranscripts
	if err := json.Unmarshal(data, &pt); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	entries := make([]TranscriptEntry, 0, len(pt.Transcripts))
	for _, e := range pt.Transcripts {
		e.ID = strings.TrimSpace(e.ID)
		e.ChatKey = strings.TrimSpace(e.ChatKey)
		e.ChatName = strings.TrimSpace(e.ChatName)
		e.SenderName = strings.TrimSpace(e.SenderName)
		e.SenderJID = strings.TrimSpace(e.SenderJID)
		e.Delivery = config.NormalizeDelivery(e.Delivery)
		if e.ID == "" {
			e.ID = newTranscriptID()
		}
		entries = append(entries, e)
		if len(entries) >= s.maxEntries {
			break
		}
	}
	s.entries = entries
	return s, nil
}

// SetMaxEntries overrides the maximum number of retained transcriptions.
func (s *TranscriptStore) SetMaxEntries(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 0 {
		s.maxEntries = n
		if len(s.entries) > n {
			s.entries = slices.Clone(s.entries[:n])
		}
	}
}

// SetNow sets the clock used when Add receives a zero Timestamp.
func (s *TranscriptStore) SetNow(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn != nil {
		s.now = fn
	}
}

// SetLog sets the logger used to report persistence failures.
func (s *TranscriptStore) SetLog(log *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = log
}

func (s *TranscriptStore) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}

func (s *TranscriptStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Add prepends a completed transcription (newest first), trims oldest entries
// beyond the cap, and persists atomically when configured with a path.
func (s *TranscriptStore) Add(e TranscriptEntry) {
	e.ID = strings.TrimSpace(e.ID)
	if e.ID == "" {
		e.ID = newTranscriptID()
	}
	e.ChatKey = strings.TrimSpace(e.ChatKey)
	e.ChatName = strings.TrimSpace(e.ChatName)
	e.SenderName = strings.TrimSpace(e.SenderName)
	e.SenderJID = strings.TrimSpace(e.SenderJID)
	e.Delivery = config.NormalizeDelivery(e.Delivery)

	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Timestamp.IsZero() {
		e.Timestamp = s.clock()
	}
	next := make([]TranscriptEntry, 0, min(len(s.entries)+1, s.maxEntries))
	next = append(next, e)
	if s.maxEntries > 1 {
		keep := min(len(s.entries), s.maxEntries-1)
		next = append(next, s.entries[:keep]...)
	}
	s.entries = next
	if err := s.saveLocked(); err != nil {
		s.logger().Error("saving recent transcriptions failed", "err", err)
	}
}

// List returns stored transcriptions ordered newest-first. When limit > 0, at
// most limit entries are returned.
func (s *TranscriptStore) List(limit int) []TranscriptEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.entries)
	if limit > 0 && n > limit {
		n = limit
	}
	if n == 0 {
		return nil
	}
	return slices.Clone(s.entries[:n])
}

// Clear removes all stored transcriptions and persists the empty list.
func (s *TranscriptStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		if err := writeTranscriptsAtomic(s.path, persistedTranscripts{Transcripts: []TranscriptEntry{}}); err != nil {
			return err
		}
	}
	s.entries = nil
	return nil
}

// Reset clears all stored transcriptions from memory and deletes the persisted file.
func (s *TranscriptStore) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s.entries = nil
	return nil
}

func (s *TranscriptStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	snap := persistedTranscripts{Transcripts: s.entries}
	if snap.Transcripts == nil {
		snap.Transcripts = []TranscriptEntry{}
	}
	return writeTranscriptsAtomic(s.path, snap)
}

func newTranscriptID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func writeTranscriptsAtomic(path string, pt persistedTranscripts) error {
	data, err := json.MarshalIndent(pt, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".transcripts-*.json")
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
