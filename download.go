package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// download is what a downloaded file must match. A zero field is not
// checked.
type download struct {
	size   int64
	sha256 string // lowercase hex
}

// downloadFile downloads url into a new file beside dest, named
// "<dest's name>.*.incomplete", and returns that file's path. The file
// holds exactly the size HEAD reports and matches want. On any error the
// file is deleted, including when ctx is cancelled. dest's directory must
// exist. progress, if not nil, is called at most twice a second and once at
// the end.
func downloadFile(ctx context.Context, client *http.Client, url, dest string, want download, progress func(done, total int64)) (string, error) {
	size, err := headSize(ctx, client, url)
	if err != nil {
		return "", err
	}
	if want.size != 0 && size != want.size {
		return "", fmt.Errorf("%s is %d bytes, but the catalog says %d", url, size, want.size)
	}
	dir := filepath.Dir(dest)
	free, err := freeSpace(dir)
	if err != nil {
		return "", err
	}
	if err := checkSpace(free, size, dir); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading %s: %s", url, resp.Status)
	}

	f, err := os.CreateTemp(dir, filepath.Base(dest)+".*.incomplete")
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	var w io.Writer = f
	if want.sha256 != "" {
		w = io.MultiWriter(f, hash)
	}
	// One byte past the size is enough to know the body is too long, so a
	// server that sends more cannot fill the disk.
	body := &progressReader{r: io.LimitReader(resp.Body, size+1), total: size, progress: progress}
	// Hiding the file's ReadFrom makes CopyBuffer use the buffer.
	n, err := io.CopyBuffer(struct{ io.Writer }{w}, body, make([]byte, copyBufferSize))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
		err = fmt.Errorf("downloading %s: %w", url, err)
	case n != size:
		err = fmt.Errorf("downloading %s: got %d bytes, expected %d", url, n, size)
	case want.sha256 != "" && hex.EncodeToString(hash.Sum(nil)) != want.sha256:
		err = fmt.Errorf("downloading %s: the SHA-256 does not match the catalog", url)
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	if progress != nil {
		progress(n, size)
	}
	return f.Name(), nil
}

// copyBufferSize is how much of a download is read and written at once.
const copyBufferSize = 256 << 10

// headSize returns the size a HEAD request for url reports.
func headSize(ctx context.Context, client *http.Client, url string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("checking %s: %s", url, resp.Status)
	}
	size, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("checking %s: no size given", url)
	}
	return size, nil
}

// checkSpace returns an error if free bytes cannot hold need bytes in dir.
// A negative free means unknown, and passes.
func checkSpace(free, need int64, dir string) error {
	if free >= 0 && free < need {
		return fmt.Errorf("not enough space in %s: needs %s, %s free", dir, humanSize(need), humanSize(free))
	}
	return nil
}

// humanSize formats n bytes in decimal units: "8.8 GB", "512 B".
func humanSize(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1f kB", float64(n)/1e3)
	}
	return fmt.Sprintf("%d B", n)
}

// progressReader calls progress as bytes are read from r, at most twice a
// second.
type progressReader struct {
	r        io.Reader
	total    int64
	done     int64
	last     time.Time
	progress func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.progress != nil && time.Since(p.last) >= 500*time.Millisecond {
		p.last = time.Now()
		p.progress(p.done, p.total)
	}
	return n, err
}

// newDownloadClient returns a client for downloads of any length: it has no
// overall timeout, but a connection that sends or receives nothing for
// network_timeout_seconds fails, as does a server that takes that long to
// answer. Redirects must stay on https.
func newDownloadClient(cfg config) (*http.Client, error) {
	seconds, err := cfg.getNumber("network_timeout_seconds")
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(seconds) * time.Second
	dialer := &net.Dialer{Timeout: timeout}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &idleConn{Conn: conn, timeout: timeout}, nil
	}
	transport.MaxIdleConnsPerHost = maxParallelPulls // so pulls sharing the client reuse connections
	transport.ResponseHeaderTimeout = timeout
	// Asking for gzip would let a server send a body whose length differs
	// from the size HEAD reports.
	transport.DisableCompression = true
	return &http.Client{Transport: transport, CheckRedirect: httpsOnly}, nil
}

// deadlineInterval is how often an idleConn moves its read deadline.
const deadlineInterval = time.Second

// idleConn is a connection whose every read and write must make progress
// within timeout; a read may take up to deadlineInterval longer. Like
// net/http, callers must not read from it concurrently.
type idleConn struct {
	net.Conn
	timeout time.Duration
	moved   time.Time // when Read last moved the read deadline
}

func (c *idleConn) Read(b []byte) (int, error) {
	// A fast download reads thousands of times a second, so the deadline
	// moves at most once per interval. The extra interval keeps it at least
	// timeout away from every read.
	if now := time.Now(); now.Sub(c.moved) >= deadlineInterval {
		c.Conn.SetReadDeadline(now.Add(c.timeout + deadlineInterval))
		c.moved = now
	}
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	now := time.Now()
	c.Conn.SetWriteDeadline(now.Add(c.timeout))
	// A read may already be waiting on a kept-alive connection, so the
	// answer to this write gets the full time too.
	c.Conn.SetReadDeadline(now.Add(c.timeout + deadlineInterval))
	return c.Conn.Write(b)
}
