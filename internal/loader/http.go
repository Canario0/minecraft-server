package loader

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const (
	defaultIdle = 30 * time.Second
	// maxLauncher is far above the real launcher, which is a few hundred KiB.
	maxLauncher = 64 << 20
	// maxGameJar bounds the size that a version document may declare.
	maxGameJar = 1 << 30
)

// maxJSON caps the JSON documents read from the network. A variable so tests
// need not send megabytes.
var maxJSON int64 = 8 << 20

var (
	errIdle             = errors.New("no data received")
	errTooManyRedirects = errors.New("too many redirects")
)

// projectURL is where mcsctl is made, for the services it downloads from.
const projectURL = "https://github.com/Canario0/minecraft-server"

// checkURL accepts https URLs, and plain http only for loopback hosts, which
// is how tests reach their local servers.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" && u.Hostname() != "" {
		if u.Scheme == "https" || u.Scheme == "http" && isLoopback(u.Hostname()) {
			return nil
		}
	}
	return fail("loader.insecure_url", raw)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// body is a response body that gives up when no byte arrives for a while, so
// that a slow link works but a stalled one does not hang.
type body struct {
	io.ReadCloser
	timer    *time.Timer
	idle     time.Duration
	cancel   context.CancelFunc
	timedOut *atomic.Bool
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && b.timedOut.Load() {
		err = errIdle
	}
	b.timer.Reset(b.idle)
	return n, err
}

func (b *body) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// get starts a GET of raw and returns its body. The caller closes it.
func (c *Client) get(ctx context.Context, raw string) (*body, *http.Response, error) {
	if err := checkURL(raw); err != nil {
		return nil, nil, err
	}
	idle := c.IdleTimeout
	if idle <= 0 {
		idle = defaultIdle
	}
	rctx, cancel := context.WithCancel(ctx)
	var timedOut atomic.Bool
	timer := time.AfterFunc(idle, func() { timedOut.Store(true); cancel() })
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, raw, nil)
	if err != nil {
		timer.Stop()
		cancel()
		return nil, nil, fetchFailed(raw, err)
	}
	version := c.Version
	if version == "" {
		version = "dev"
	}
	// Paper's API asks every client to say how to reach whoever makes it.
	req.Header.Set("User-Agent", "mcsctl/"+version+" ("+projectURL+")")
	hc := http.Client{CheckRedirect: checkRedirect}
	if c.HTTP != nil {
		hc = *c.HTTP
		hc.CheckRedirect = checkRedirect
	}
	resp, err := hc.Do(req)
	if err != nil {
		timer.Stop()
		cancel()
		return nil, nil, c.netErr(ctx, raw, err, timedOut.Load())
	}
	b := &body{ReadCloser: resp.Body, timer: timer, idle: idle, cancel: cancel, timedOut: &timedOut}
	if resp.StatusCode != http.StatusOK {
		b.Close()
		return nil, nil, fail("loader.http_status", raw, strconv.Itoa(resp.StatusCode))
	}
	return b, resp, nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errTooManyRedirects
	}
	// A redirect never takes a connection from https to plain http, not even to
	// loopback.
	for _, v := range via {
		if v.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fail("loader.insecure_url", req.URL.String())
		}
	}
	return checkURL(req.URL.String())
}

// netErr turns an error of the transport into one for the user. A cancelled
// context is passed on as is.
func (c *Client) netErr(ctx context.Context, raw string, err error, timedOut bool) error {
	var te *Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &te):
		return te // a refused redirect
	case timedOut || errors.Is(err, errIdle):
		return fail("loader.timeout", raw)
	}
	return fetchFailed(raw, err)
}

// fetchFailed says why raw could not be downloaded in the words of the person. What
// the system said stays in the error, for the log.
func fetchFailed(raw string, err error) error {
	host := raw
	if u, perr := url.Parse(raw); perr == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	var dns *net.DNSError
	var verify *tls.CertificateVerificationError
	var header tls.RecordHeaderError
	var alert tls.AlertError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &dns):
		return &Error{Msg: msg("loader.no_host", host), Err: err}
	case errors.As(err, &verify), errors.As(err, &header), errors.As(err, &alert),
		errors.As(err, &hostname), errors.As(err, &authority), errors.As(err, &invalid):
		return &Error{Msg: msg("loader.tls", host), Err: err}
	case errors.Is(err, errTooManyRedirects):
		return &Error{Msg: msg("loader.redirects", raw), Err: err}
	}
	if reason := i18n.Reason(err); i18n.IsReason(reason) {
		return &Error{Msg: msg("loader.fetch_failed", raw, reason), Err: err}
	}
	return &Error{Msg: msg("loader.no_connection", raw), Err: err}
}

// readAll reads at most max bytes of the response of raw.
func (c *Client) readAll(ctx context.Context, raw string, max int64) ([]byte, error) {
	b, _, err := c.get(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	data, err := io.ReadAll(io.LimitReader(b, max+1))
	if err != nil {
		return nil, c.netErr(ctx, raw, err, false)
	}
	if int64(len(data)) > max {
		return nil, fail("loader.too_big", raw)
	}
	return data, nil
}

func (c *Client) getJSON(ctx context.Context, raw string, v any) error {
	data, err := c.readAll(ctx, raw, maxJSON)
	if err != nil {
		return err
	}
	return decode(raw, data, v)
}

func decode(raw string, data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fail("loader.bad_response", raw, err.Error())
	}
	return nil
}

// download saves the response of raw to path, reading at most max bytes. If
// wantSum is not empty it must be the hex digest of the content, made with h.
// It returns the digest. A response of another size than want (when not 0) is
// an error.
func (c *Client) download(ctx context.Context, raw, path string, max, want int64, h hash.Hash, wantSum string) (string, error) {
	b, resp, err := c.get(ctx, raw)
	if err != nil {
		return "", err
	}
	defer b.Close()
	if resp.ContentLength > max {
		return "", fail("loader.too_big", raw)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", ioErr(path, err)
	}
	defer f.Close()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(b, max+1))
	if err != nil {
		if _, ok := err.(*os.PathError); ok {
			return "", ioErr(path, err)
		}
		return "", c.netErr(ctx, raw, err, false)
	}
	if n > max {
		return "", fail("loader.too_big", raw)
	}
	if err := f.Close(); err != nil {
		return "", ioErr(path, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want != 0 && n != want || wantSum != "" && sum != wantSum {
		return "", fail("loader.checksum", raw)
	}
	return sum, nil
}

func newSHA1() hash.Hash   { return sha1.New() }
func newSHA256() hash.Hash { return sha256.New() }

func ioErr(path string, err error) error {
	return &Error{Msg: msg("loader.io", path, i18n.Reason(err)), Err: err}
}
