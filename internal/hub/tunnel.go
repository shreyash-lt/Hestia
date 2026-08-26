package hub

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// TunnelNotInstalled means cloudflared is not on PATH. The hub still runs;
// only the public URL is unavailable.
var TunnelNotInstalled = errors.New("cloudflared not found on PATH")

var tunnelURLRe = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// Tunnel is a running `cloudflared tunnel --url ...` child process.
type Tunnel struct {
	URL  string
	cmd  *exec.Cmd
	once sync.Once
}

// StartTunnel spawns a Cloudflare quick tunnel to the local hub and waits for
// the public URL to appear in cloudflared's output (DESIGN.md §11).
//
// Quick tunnels need no Cloudflare account, but the URL changes on every
// restart — which is exactly why `hestia config set hub_url` exists.
func StartTunnel(ctx context.Context, localURL string, wait time.Duration) (*Tunnel, error) {
	bin, err := exec.LookPath("cloudflared")
	if err != nil {
		return nil, TunnelNotInstalled
	}
	cmd := exec.Command(bin, "tunnel", "--url", localURL, "--no-autoupdate")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start cloudflared: %w", err)
	}
	t := &Tunnel{cmd: cmd}

	// cloudflared prints the URL in a banner on stderr, but has moved it
	// between streams across versions: watch both.
	found := make(chan string, 1)
	for _, stream := range []io.Reader{stderr, stdout} {
		go func(r io.Reader) {
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				line := sc.Text()
				if m := tunnelURLRe.FindString(line); m != "" {
					select {
					case found <- m:
					default:
					}
				}
				if strings.Contains(line, "ERR ") {
					log.Printf("cloudflared: %s", line)
				}
			}
		}(stream)
	}

	select {
	case url := <-found:
		t.URL = url
		go func() {
			<-ctx.Done()
			t.Stop()
		}()
		return t, nil
	case <-time.After(wait):
		t.Stop()
		return nil, fmt.Errorf("cloudflared did not report a tunnel URL within %s", wait)
	case <-ctx.Done():
		t.Stop()
		return nil, ctx.Err()
	}
}

// Stop kills the tunnel child process. Safe to call more than once.
func (t *Tunnel) Stop() {
	t.once.Do(func() {
		if t.cmd != nil && t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
			_ = t.cmd.Wait()
		}
	})
}
