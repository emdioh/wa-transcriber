package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestChatTrackerRecordMergeAndOrder(t *testing.T) {
	tr := NewChatTracker()
	t1 := t0
	t2 := t0.Add(time.Minute)
	t3 := t0.Add(2 * time.Minute)

	// First seen under LID with no name.
	tr.Record(ChatEntry{
		Key:      "777@lid",
		LastSeen: t1,
	})
	// Later seen with canonical PN + LID alt and a display name.
	tr.Record(ChatEntry{
		Key:      "393331111111@s.whatsapp.net",
		AltKeys:  []string{"777@lid"},
		Name:     "Anna",
		LastSeen: t2,
	})
	// Later seen again via LID only, with empty name and newer timestamp:
	// must NOT downgrade canonical key or wipe the display name.
	tr.Record(ChatEntry{
		Key:      "777@lid",
		LastSeen: t3,
	})

	recent := tr.Recent(0)
	if len(recent) != 1 {
		t.Fatalf("recent len = %d, want 1: %+v", len(recent), recent)
	}
	got := recent[0]
	if got.Key != "393331111111@s.whatsapp.net" {
		t.Fatalf("Key = %q, want canonical PN", got.Key)
	}
	if !slices.Equal(got.AltKeys, []string{"777@lid"}) {
		t.Fatalf("AltKeys = %v, want [777@lid]", got.AltKeys)
	}
	if got.Name != "Anna" {
		t.Fatalf("Name = %q, want Anna", got.Name)
	}
	if !got.LastSeen.Equal(t3) {
		t.Fatalf("LastSeen = %v, want %v", got.LastSeen, t3)
	}
	if !tr.HasKey("777@lid") || !tr.HasKey("393331111111@s.whatsapp.net") {
		t.Fatal("HasKey failed to match both canonical and alt key")
	}
	if name := tr.NameFor("777@lid"); name != "Anna" {
		t.Fatalf("NameFor(lid) = %q, want Anna", name)
	}

	// Older replay must not move LastSeen backward.
	tr.Record(ChatEntry{
		Key:      "393331111111@s.whatsapp.net",
		LastSeen: t1,
	})
	if e, _ := tr.Get("393331111111@s.whatsapp.net"); !e.LastSeen.Equal(t3) {
		t.Fatalf("older replay regressed LastSeen to %v", e.LastSeen)
	}
}

func TestChatTrackerPersistenceAndReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")

	// Missing file opens cleanly as empty.
	tr, err := OpenChatTracker(path)
	if err != nil {
		t.Fatalf("OpenChatTracker(missing) = %v", err)
	}
	if len(tr.Recent(0)) != 0 {
		t.Fatalf("expected empty tracker, got %+v", tr.Recent(0))
	}

	tr.Record(ChatEntry{
		Key:      "393331111111@s.whatsapp.net",
		AltKeys:  []string{"777@lid"},
		Name:     "Anna",
		LastSeen: t0,
	})
	tr.Record(ChatEntry{
		Key:      "120363000001@g.us",
		Name:     "Family",
		IsGroup:  true,
		LastSeen: t0.Add(time.Minute),
	})

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("persisted file missing: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file mode = %o, want 0600", perm)
	}

	// Re-open from disk and verify order & fields.
	reloaded, err := OpenChatTracker(path)
	if err != nil {
		t.Fatalf("OpenChatTracker(reload) = %v", err)
	}
	got := reloaded.Recent(0)
	if len(got) != 2 {
		t.Fatalf("reloaded len = %d, want 2", len(got))
	}
	if got[0].Key != "120363000001@g.us" || got[0].Name != "Family" || !got[0].IsGroup {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Key != "393331111111@s.whatsapp.net" || got[1].Name != "Anna" || !slices.Equal(got[1].AltKeys, []string{"777@lid"}) {
		t.Fatalf("got[1] = %+v", got[1])
	}

	// Reset removes the file and clears memory.
	if err := reloaded.Reset(); err != nil {
		t.Fatalf("Reset = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists after Reset: %v", err)
	}
	if len(reloaded.Recent(0)) != 0 {
		t.Fatalf("entries remain after Reset: %+v", reloaded.Recent(0))
	}

	// Corrupt JSON returns an error.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenChatTracker(path); err == nil {
		t.Fatal("expected error on corrupt chats.json")
	}
}

func TestChatTrackerBoundedSizePreservesOverridden(t *testing.T) {
	tr := NewChatTracker()
	tr.SetMaxEntries(5)
	protected := map[string]bool{
		"overridden1@s.whatsapp.net": true,
		"overridden2-lid@lid":        true,
	}
	tr.SetProtected(func() map[string]bool { return protected })

	// Record the two oldest chats as overridden (one via canonical key, one via alt key).
	tr.Record(ChatEntry{
		Key:      "overridden1@s.whatsapp.net",
		Name:     "VIP One",
		LastSeen: t0,
	})
	tr.Record(ChatEntry{
		Key:      "overridden2@s.whatsapp.net",
		AltKeys:  []string{"overridden2-lid@lid"},
		Name:     "VIP Two",
		LastSeen: t0.Add(time.Second),
	})

	// Record 8 newer non-overridden chats.
	for i := range 8 {
		tr.Record(ChatEntry{
			Key:      fmt.Sprintf("3933300000%02d@s.whatsapp.net", i),
			Name:     fmt.Sprintf("User %d", i),
			LastSeen: t0.Add(time.Duration(i+2) * time.Minute),
		})
	}

	got := tr.Recent(0)
	if len(got) != 5 {
		t.Fatalf("len = %d, want 5: %+v", len(got), got)
	}
	// Both oldest overridden chats must survive with their names intact.
	if tr.NameFor("overridden1@s.whatsapp.net") != "VIP One" {
		t.Fatal("overridden1 was evicted")
	}
	if tr.NameFor("overridden2@s.whatsapp.net") != "VIP Two" {
		t.Fatal("overridden2 (protected by alt key) was evicted")
	}
	// The 3 most recent non-overridden chats (Users 5, 6, 7) survive; Users 0..4 were evicted.
	for i := range 5 {
		k := fmt.Sprintf("3933300000%02d@s.whatsapp.net", i)
		if tr.HasKey(k) {
			t.Fatalf("old non-overridden chat %s should have been evicted", k)
		}
	}
	for i := 5; i < 8; i++ {
		k := fmt.Sprintf("3933300000%02d@s.whatsapp.net", i)
		if !tr.HasKey(k) {
			t.Fatalf("recent non-overridden chat %s should have survived", k)
		}
	}
}

func TestChatEntryDisplayNameFallback(t *testing.T) {
	cases := []struct {
		e    ChatEntry
		want string
	}{
		{ChatEntry{Key: "393331111111@s.whatsapp.net", Name: "Anna"}, "Anna"},
		{ChatEntry{Key: "393331111111@s.whatsapp.net"}, "+393331111111"},
		{ChatEntry{Key: "120363000001@g.us"}, "120363000001@g.us"},
		{ChatEntry{Key: "777@lid"}, "777@lid"},
	}
	for _, tc := range cases {
		if got := tc.e.DisplayName(); got != tc.want {
			t.Errorf("DisplayName(%+v) = %q, want %q", tc.e, got, tc.want)
		}
	}
}

func TestChatTrackerConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	tr, err := OpenChatTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	tr.SetMaxEntries(20)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				k := fmt.Sprintf("39333000%04d@s.whatsapp.net", (id*7+i)%30)
				tr.Record(ChatEntry{
					Key:      k,
					Name:     fmt.Sprintf("Chat-%d", i),
					LastSeen: t0.Add(time.Duration(id*100+i) * time.Second),
				})
				_ = tr.Recent(10)
				_ = tr.HasKey(k)
				_ = tr.NameFor(k)
				_, _ = tr.Get(k)
			}
		}(g)
	}
	wg.Wait()

	if n := len(tr.Recent(0)); n == 0 || n > 20 {
		t.Fatalf("final count = %d, want 1..20", n)
	}
}
