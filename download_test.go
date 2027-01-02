package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDownloadFile(t *testing.T) {
	const body = "a container image"
	sum := sha256.Sum256([]byte(body))
	goodHash := hex.EncodeToString(sum[:])
	tests := []struct {
		name      string
		headSize  int    // the size HEAD reports; len(body) when zero
		headless  bool   // HEAD gives no Content-Length
		status    int    // the status of both requests; 200 when zero
		get       string // the GET body; body when empty
		short     bool   // the GET promises len(body) bytes but sends fewer
		want      download
		wantErr   string
		wantCalls bool // progress was called with the full size
	}{
		{name: "download", wantCalls: true},
		{name: "matching SHA-256", want: download{size: int64(len(body)), sha256: goodHash}, wantCalls: true},
		{name: "wrong SHA-256", want: download{sha256: strings.Repeat("0", 64)}, wantErr: "SHA-256 does not match"},
		{name: "size differs from the catalog", want: download{size: 5}, wantErr: "but the catalog says 5"},
		{name: "not found", status: http.StatusNotFound, wantErr: "404"},
		{name: "no size", headless: true, wantErr: "no size given"},
		{name: "short body", short: true, wantErr: "unexpected EOF"},
		{name: "body longer than HEAD said", get: body + body, wantErr: "expected 17"},
		{name: "body shorter than HEAD said", headSize: 100, wantErr: "got 17 bytes, expected 100"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.status != 0 {
					w.WriteHeader(tt.status)
					return
				}
				if r.Method == http.MethodHead {
					size := tt.headSize
					if size == 0 {
						size = len(body)
					}
					if !tt.headless {
						w.Header().Set("Content-Length", strconv.Itoa(size))
					}
					return
				}
				get := tt.get
				if get == "" {
					get = body
				}
				if tt.short {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					get = body[:5]
				} else {
					// No Content-Length, so the body ends only when the
					// server stops sending.
					w.Header().Set("Transfer-Encoding", "chunked")
				}
				w.Write([]byte(get))
			}))
			defer srv.Close()

			dir := t.TempDir()
			dest := filepath.Join(dir, "fsl.simg")
			// Files a download must leave alone.
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dest+".1.incomplete", []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, dest+".2.incomplete"); err != nil {
				t.Fatal(err)
			}

			var calls [][2]int64
			path, err := downloadFile(context.Background(), srv.Client(), srv.URL+"/fsl.simg", dest, tt.want, func(done, total int64) {
				calls = append(calls, [2]int64{done, total})
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			matches, _ := filepath.Glob(dest + ".*.incomplete")
			wantFiles := 2
			if err == nil {
				wantFiles = 3
				got, readErr := os.ReadFile(path)
				if readErr != nil || string(got) != body {
					t.Errorf("downloaded %q, %v; want %q", got, readErr, body)
				}
			}
			if len(matches) != wantFiles {
				t.Errorf("incomplete files = %q, want %d (a failed download deletes its own)", matches, wantFiles)
			}
			if got, _ := os.ReadFile(outside); string(got) != "keep" {
				t.Errorf("the symlink's target was changed to %q", got)
			}
			if got, _ := os.ReadFile(dest + ".1.incomplete"); string(got) != "old" {
				t.Errorf("an earlier incomplete file was changed to %q", got)
			}
			last := len(calls) - 1
			if tt.wantCalls && (last < 0 || calls[last] != [2]int64{int64(len(body)), int64(len(body))}) {
				t.Errorf("progress calls = %v, want the last to be the full size", calls)
			}
		})
	}
}

func TestCheckSpace(t *testing.T) {
	tests := []struct {
		name    string
		free    int64
		need    int64
		wantErr string
	}{
		{name: "enough", free: 10, need: 10},
		{name: "unknown", free: -1, need: 10},
		{name: "too little", free: 3_100_000_000, need: 8_800_000_000, wantErr: "not enough space in /store: needs 8.8 GB, 3.1 GB free"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkSpace(tt.free, tt.need, "/store")
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestHumanSize(t *testing.T) {
	tests := []struct {
		n    int64
		want string
	}{
		{n: 512, want: "512 B"},
		{n: 1_500, want: "1.5 kB"},
		{n: 97_243_136, want: "97.2 MB"},
		{n: 8_760_000_000, want: "8.8 GB"},
	}
	for _, tt := range tests {
		if got := humanSize(tt.n); got != tt.want {
			t.Errorf("humanSize(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}

func TestNewDownloadClient(t *testing.T) {
	cfg := config{overrides: map[string]string{}}
	client, err := newDownloadClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if client.Timeout != 0 {
		t.Errorf("Timeout = %v, want none", client.Timeout)
	}
	transport := client.Transport.(*http.Transport)
	if transport.ResponseHeaderTimeout == 0 || !transport.DisableCompression {
		t.Errorf("ResponseHeaderTimeout = %v, DisableCompression = %v", transport.ResponseHeaderTimeout, transport.DisableCompression)
	}
}

// deadlineConn records the deadlines set on it. Its reads and writes do
// nothing.
type deadlineConn struct {
	net.Conn
	reads, writes []time.Time
}

func (c *deadlineConn) Read([]byte) (int, error)          { return 1, nil }
func (c *deadlineConn) Write(b []byte) (int, error)       { return len(b), nil }
func (c *deadlineConn) SetReadDeadline(t time.Time) error { c.reads = append(c.reads, t); return nil }
func (c *deadlineConn) SetWriteDeadline(t time.Time) error {
	c.writes = append(c.writes, t)
	return nil
}

func TestIdleConnDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 30 * time.Second
		inner := &deadlineConn{}
		conn := &idleConn{Conn: inner, timeout: timeout}
		// 3.5 seconds of reads, a millisecond apart: at 0, 1, 2 and 3 s the
		// deadline moves.
		for range 3500 {
			conn.Read(nil)
			if left := time.Until(inner.reads[len(inner.reads)-1]); left < timeout || left > timeout+deadlineInterval {
				t.Fatalf("a read has %v, want from %v to %v", left, timeout, timeout+deadlineInterval)
			}
			time.Sleep(time.Millisecond)
		}
		if len(inner.reads) != 4 {
			t.Errorf("the read deadline was set %d times, want 4", len(inner.reads))
		}
		// A write gives a read already waiting the full time.
		conn.Write(nil)
		if len(inner.writes) != 1 || time.Until(inner.writes[0]) != timeout {
			t.Errorf("write deadlines = %v, want one %v away", inner.writes, timeout)
		}
		if left := time.Until(inner.reads[len(inner.reads)-1]); len(inner.reads) != 5 || left < timeout {
			t.Errorf("after a write, a read has %v (set %d times), want at least %v", left, len(inner.reads), timeout)
		}
	})
}

// A server that stops sending still fails the download.
func TestDownloadStalls(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		if r.Method == http.MethodGet {
			w.Write([]byte("start"))
			w.(http.Flusher).Flush()
			<-stop
		}
	}))
	defer srv.Close()
	defer close(stop)
	client, err := newDownloadClient(config{overrides: map[string]string{"network_timeout_seconds": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = downloadFile(context.Background(), client, srv.URL, filepath.Join(t.TempDir(), "fsl.simg"), download{}, nil)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("error = %v, want a timeout", err)
	}
}

// bodyTransport answers every request with size bytes, and records the
// largest read made of a body.
type bodyTransport struct{ size, largest int }

func (b *bodyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Length": {strconv.Itoa(b.size)}}, Body: http.NoBody, Request: r}
	if r.Method == http.MethodGet {
		resp.Body = &recordedBody{t: b, left: b.size}
	}
	return resp, nil
}

type recordedBody struct {
	t    *bodyTransport
	left int
}

func (b *recordedBody) Read(p []byte) (int, error) {
	b.t.largest = max(b.t.largest, len(p))
	if b.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.left)
	b.left -= n
	return n, nil
}

func (b *recordedBody) Close() error { return nil }

func TestDownloadBuffer(t *testing.T) {
	for _, want := range []download{{}, {sha256: fmt.Sprintf("%x", sha256.Sum256(make([]byte, 1<<20)))}} {
		transport := &bodyTransport{size: 1 << 20}
		_, err := downloadFile(context.Background(), &http.Client{Transport: transport}, "https://example.org/x",
			filepath.Join(t.TempDir(), "fsl.simg"), want, nil)
		if err != nil || transport.largest != copyBufferSize {
			t.Errorf("with SHA-256 %q: largest read %d, %v; want %d", want.sha256, transport.largest, err, copyBufferSize)
		}
	}
}
