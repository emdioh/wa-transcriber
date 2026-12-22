package netmgr

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/emdioh/wa-transcriber/internal/proc"
)

// Runner executes external commands. It exists so tests can script command
// sequences without touching real binaries or hardware.
type Runner interface {
	// Run runs name with args and returns its combined output when it exits 0.
	// A non-zero exit is returned as an error carrying the output.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Start launches a long-lived command. Stop terminates it; Wait blocks
	// until it exits and returns its error.
	Start(ctx context.Context, name string, args ...string) (Stop func(), Wait func() error, err error)
}

// execRunner runs real commands on the device.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := proc.CombinedOutput(cmd)
	return out, err
}

func (execRunner) Start(ctx context.Context, name string, args ...string) (Stop func(), Wait func() error, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out := &tailBuffer{max: 2048}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := proc.Start(cmd); err != nil {
		return nil, nil, err
	}
	stop := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	// Through the table like every other child: as init, a pid nobody waits
	// for is a zombie for the lifetime of the machine.
	wait := func() error {
		err := proc.Wait(cmd)
		if err != nil {
			if msg := strings.TrimSpace(out.String()); msg != "" {
				return fmt.Errorf("%w: %s", err, msg)
			}
		}
		return err
	}
	return stop, wait, nil
}

// tailBuffer keeps only the last max bytes written to it so long-lived daemons
// (wpa_supplicant, hostapd) cannot grow memory unboundedly while still
// surfacing their exit diagnostics in Wait().
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if over := len(b.buf) + len(p) - b.max; over > 0 {
		copy(b.buf, b.buf[over:])
		b.buf = b.buf[:len(b.buf)-over]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
