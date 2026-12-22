package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/emdioh/wa-transcriber/internal/config"
)

func TestTranscriptStoreAddListCapAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcripts.json")
	s, err := OpenTranscriptStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s.SetMaxEntries(3)
	now := t0
	s.SetNow(func() time.Time { return now })

	if got := s.List(0); len(got) != 0 {
		t.Fatalf("initial List = %+v, want empty", got)
	}

	for i := 1; i <= 5; i++ {
		now = t0.Add(time.Duration(i) * time.Minute)
		s.Add(TranscriptEntry{
			ChatKey:    fmt.Sprintf("39333000000%d@s.whatsapp.net", i),
			ChatName:   fmt.Sprintf("Chat %d", i),
			SenderName: fmt.Sprintf("Sender %d", i),
			SenderJID:  fmt.Sprintf("39333000000%d@s.whatsapp.net", i),
			Text:       fmt.Sprintf("msg %d", i),
			Delivery:   config.DeliveryLocal,
			OnDemand:   i%2 == 0,
		})
	}

	// File permissions must be 0600 (transcriptions are private).
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}

	got := s.List(0)
	if len(got) != 3 {
		t.Fatalf("len(List) = %d, want 3", len(got))
	}
	// Newest first: 5, 4, 3.
	for idx, want := range []string{"msg 5", "msg 4", "msg 3"} {
		if got[idx].Text != want || got[idx].ID == "" {
			t.Fatalf("got[%d] = %+v, want text %q with non-empty ID", idx, got[idx], want)
		}
	}

	// Limit parameter returns only top N.
	limited := s.List(2)
	if len(limited) != 2 || limited[0].Text != "msg 5" || limited[1].Text != "msg 4" {
		t.Fatalf("List(2) = %+v", limited)
	}

	// Reload from disk preserves newest-first order and fields.
	reloaded, err := OpenTranscriptStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rgot := reloaded.List(0)
	if len(rgot) != 3 || rgot[0].Text != "msg 5" || rgot[1].Text != "msg 4" || !rgot[1].OnDemand || rgot[2].Text != "msg 3" {
		t.Fatalf("reloaded = %+v", rgot)
	}

	// Clear empties memory and persists empty list.
	if err := reloaded.Clear(); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.List(0)) != 0 {
		t.Fatal("Clear did not empty in-memory entries")
	}
	afterClear, err := OpenTranscriptStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterClear.List(0)) != 0 {
		t.Fatalf("after Clear reload = %+v", afterClear.List(0))
	}

	// Reset removes the file from disk and is idempotent.
	if err := reloaded.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists after Reset: %v", err)
	}
	if err := reloaded.Reset(); err != nil {
		t.Fatalf("second Reset failed: %v", err)
	}
}

func TestTranscriptStoreDisplayHelpersAndConcurrency(t *testing.T) {
	e1 := TranscriptEntry{ChatKey: "393331111111@s.whatsapp.net", SenderJID: "393332222222@s.whatsapp.net"}
	if got := e1.DisplayChat(); got != "+393331111111" {
		t.Fatalf("DisplayChat = %q", got)
	}
	if got := e1.DisplaySender(); got != "+393332222222" {
		t.Fatalf("DisplaySender = %q", got)
	}
	e2 := TranscriptEntry{ChatKey: "120363000001@g.us", ChatName: "Family", SenderName: "Alice"}
	if got := e2.DisplayChat(); got != "Family" {
		t.Fatalf("DisplayChat = %q", got)
	}
	if got := e2.DisplaySender(); got != "Alice" {
		t.Fatalf("DisplaySender = %q", got)
	}

	// Concurrent in-memory use under -race.
	s := NewTranscriptStore()
	s.SetMaxEntries(20)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				s.Add(TranscriptEntry{
					ChatKey:  fmt.Sprintf("chat-%d", id),
					Text:     fmt.Sprintf("g%d-%d", id, i),
					Delivery: config.DeliveryChat,
				})
				_ = s.List(5)
			}
		}(g)
	}
	wg.Wait()
	if got := len(s.List(0)); got != 20 {
		t.Fatalf("len after concurrent adds = %d, want 20", got)
	}
}
