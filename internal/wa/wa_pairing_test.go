package wa

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"

	"github.com/emdioh/wa-transcriber/internal/status"
)

// A channel created for one connect attempt must survive that attempt
// failing. whatsmeow removes its QR event handler only when the channel
// closes, so a second GetQRChannel after a failed connect leaves the first
// handler behind with a cancelled context; it then disconnects the live
// socket as soon as the next QR code arrives, and the phone reports
// "cannot pair" on a code that is already dead.
func TestQRChanCacheReusesChannelAcrossFailedAttempts(t *testing.T) {
	var q qrChanCache
	var created int32
	mk := func(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
		atomic.AddInt32(&created, 1)
		return make(chan whatsmeow.QRChannelItem), nil
	}
	ctx := context.Background()

	first, err := q.get(ctx, mk)
	if err != nil {
		t.Fatalf("first get: %v", err)
	}
	// Three failed connect attempts in a row: Run retries every 5 s.
	for i := 0; i < 3; i++ {
		got, err := q.get(ctx, mk)
		if err != nil {
			t.Fatalf("get %d: %v", i+2, err)
		}
		if got != first {
			t.Fatalf("get %d returned a new channel; the old handler would leak", i+2)
		}
	}
	if n := atomic.LoadInt32(&created); n != 1 {
		t.Fatalf("GetQRChannel called %d times, want 1", n)
	}

	// Once the channel is used up, the next attempt needs a new one.
	q.drop()
	second, err := q.get(ctx, mk)
	if err != nil {
		t.Fatalf("get after drop: %v", err)
	}
	if second == first {
		t.Fatal("drop did not release the channel")
	}
	if n := atomic.LoadInt32(&created); n != 2 {
		t.Fatalf("GetQRChannel called %d times after drop, want 2", n)
	}
}

func TestQRChanCacheCancelsOnDrop(t *testing.T) {
	var q qrChanCache
	ctxDone := make(chan struct{})
	mk := func(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
		go func() {
			<-ctx.Done()
			close(ctxDone)
		}()
		return make(chan whatsmeow.QRChannelItem), nil
	}
	if _, err := q.get(context.Background(), mk); err != nil {
		t.Fatalf("get: %v", err)
	}
	q.drop()
	select {
	case <-ctxDone:
	case <-time.After(2 * time.Second):
		t.Fatal("dropping the channel left its context running")
	}
}

func TestQRChanCacheDoesNotCacheErrors(t *testing.T) {
	var q qrChanCache
	var calls int32
	mk := func(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("already connected")
	}
	for i := 0; i < 2; i++ {
		if _, err := q.get(context.Background(), mk); err == nil {
			t.Fatal("want the maker's error")
		}
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("maker called %d times, want 2", n)
	}
}

func TestPairingQRReprintsURLsOnEveryRefresh(t *testing.T) {
	var qrOut, consoleOut bytes.Buffer
	var mu sync.Mutex
	curURLs := []string{"http://wa.local/", "http://192.168.1.40/"}
	var urlCalls int32

	st := status.New(time.Now())
	c := &Client{
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		opts: Options{
			Status:     st,
			QROut:      &qrOut,
			ConsoleOut: &consoleOut,
			DisplayURLs: func() []string {
				atomic.AddInt32(&urlCalls, 1)
				mu.Lock()
				defer mu.Unlock()
				return append([]string(nil), curURLs...)
			},
		},
	}

	ch := make(chan whatsmeow.QRChannelItem, 4)
	done := make(chan error, 1)
	go func() {
		done <- c.consumeQRChannel(context.Background(), ch, "")
	}()

	// First QR emission.
	ch <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "qr-code-1", Timeout: 60 * time.Second}

	// Wait until first QR has been processed before changing URLs.
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&urlCalls) < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&urlCalls) < 1 {
		t.Fatal("timed out waiting for first QR URLs lookup")
	}

	// Simulate IP and mDNS hostname change before QR refresh.
	mu.Lock()
	curURLs = []string{"http://wa-2.local/", "http://192.168.1.99/"}
	mu.Unlock()

	// Second QR refresh, then pairing success.
	ch <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "qr-code-2", Timeout: 20 * time.Second}
	ch <- whatsmeow.QRChannelSuccess
	close(ch)

	if err := <-done; err != nil {
		t.Fatalf("consumeQRChannel: %v", err)
	}

	if got := st.Snapshot().PairingCode; got != "qr:qr-code-2" {
		t.Fatalf("status pairing code = %q, want %q", got, "qr:qr-code-2")
	}
	if n := atomic.LoadInt32(&urlCalls); n != 2 {
		t.Fatalf("DisplayURLs called %d times, want 2", n)
	}

	// Both QROut and ConsoleOut must receive identical output containing both
	// QR refreshes and both sets of URLs.
	if qrOut.String() != consoleOut.String() {
		t.Fatalf("QROut and ConsoleOut diverged:\nQROut=%d bytes, ConsoleOut=%d bytes", qrOut.Len(), consoleOut.Len())
	}
	out := qrOut.String()
	for _, want := range []string{
		"WA Transcriber Web UI:",
		"  http://wa.local/",
		"  http://192.168.1.40/",
		"  http://wa-2.local/",
		"  http://192.168.1.99/",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("pairing output missing %q:\n%s", want, out)
		}
	}
	if count := strings.Count(out, "WA Transcriber Web UI:"); count != 2 {
		t.Fatalf("expected URL banner reprinted twice (once per QR), got %d", count)
	}
}

func TestPairingQRWithoutURLsOrWriters(t *testing.T) {
	t.Run("no DisplayURLs prints QR without banner", func(t *testing.T) {
		var buf bytes.Buffer
		c := &Client{opts: Options{QROut: &buf}}
		c.printPairingQR("qr-only")
		if buf.Len() == 0 {
			t.Fatal("expected QR output")
		}
		if strings.Contains(buf.String(), "WA Transcriber Web UI:") {
			t.Fatalf("unexpected URL banner when DisplayURLs is nil:\n%s", buf.String())
		}
	})

	t.Run("empty DisplayURLs prints QR without banner", func(t *testing.T) {
		var buf bytes.Buffer
		c := &Client{opts: Options{
			ConsoleOut:  &buf,
			DisplayURLs: func() []string { return []string{"", "  "} },
		}}
		c.printPairingQR("qr-console-only")
		if buf.Len() == 0 {
			t.Fatal("expected QR output on ConsoleOut")
		}
		if strings.Contains(buf.String(), "WA Transcriber Web UI:") {
			t.Fatalf("unexpected URL banner when DisplayURLs returned blank:\n%s", buf.String())
		}
	})

	t.Run("no writers skips DisplayURLs", func(t *testing.T) {
		called := false
		c := &Client{opts: Options{
			DisplayURLs: func() []string { called = true; return []string{"http://wa.local/"} },
		}}
		c.printPairingQR("qr-ignored")
		if called {
			t.Fatal("DisplayURLs should not be called when both QROut and ConsoleOut are nil")
		}
	})

	t.Run("codeOnScreen suppresses QR refresh", func(t *testing.T) {
		var buf bytes.Buffer
		c := &Client{
			log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
			pairCodeSent: true,
			opts: Options{
				QROut:       &buf,
				DisplayURLs: func() []string { return []string{"http://wa.local/"} },
			},
		}
		ch := make(chan whatsmeow.QRChannelItem, 2)
		ch <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "suppressed"}
		ch <- whatsmeow.QRChannelTimeout
		close(ch)
		err := c.consumeQRChannel(context.Background(), ch, "")
		if !errors.Is(err, errPairTimeout) {
			t.Fatalf("err = %v, want errPairTimeout", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("expected no QR output when pairing code is on screen, got:\n%s", buf.String())
		}
	})
}
