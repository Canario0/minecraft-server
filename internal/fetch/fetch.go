// SPDX-License-Identifier: GPL-3.0-only

// Package fetch is the bounded HTTP client for the services mcsctl talks to.
package fetch

import (
	"bytes"
	"context"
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

// DefaultIdle is the IdleTimeout of a Client that sets none.
const DefaultIdle = 30 * time.Second

// MaxJSON caps the JSON documents read from the network. A variable so tests
// need not send megabytes.
var MaxJSON int64 = 8 << 20

// Client makes the requests to the services. Its zero value works.
type Client struct {
	HTTP *http.Client
	// Version goes in the User-Agent: mcsctl/<Version> and where the project is.
	// Empty means "dev".
	Version string
	// IdleTimeout is how long a request may go without receiving data. There is
	// no limit on the total time, so a slow link still works. Zero means 30s.
	IdleTimeout time.Duration
}

var (
	errIdle             = errors.New("no data received")
	errTooManyRedirects = errors.New("too many redirects")
)

// projectURL is where mcsctl is made, for the services it downloads from.
const projectURL = "https://github.com/Canario0/minecraft-server"

// CheckURL accepts https URLs, and plain http only for loopback hosts, which
// is how tests reach their local servers.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" && u.Hostname() != "" {
		if u.Scheme == "https" || u.Scheme == "http" && isLoopback(u.Hostname()) {
			return nil
		}
	}
	return fail("fetch.insecure_url", raw)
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

// do starts a request to raw and returns its body. The caller closes it.
func (c *Client) do(ctx context.Context, method, raw string, payload []byte, contentType string) (*body, *http.Response, error) {
	if err := CheckURL(raw); err != nil {
		return nil, nil, err
	}
	idle := c.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdle
	}
	rctx, cancel := context.WithCancel(ctx)
	var timedOut atomic.Bool
	timer := time.AfterFunc(idle, func() { timedOut.Store(true); cancel() })
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(rctx, method, raw, reader)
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
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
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
		return nil, nil, fail("fetch.http_status", raw, strconv.Itoa(resp.StatusCode))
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
			return fail("fetch.insecure_url", req.URL.String())
		}
	}
	return CheckURL(req.URL.String())
}

// netErr turns an error of the transport into one for the user. A cancelled
// context is passed on as is.
func (c *Client) netErr(ctx context.Context, raw string, err error, timedOut bool) error {
	var te *i18n.Error
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &te):
		return te // a refused redirect
	case timedOut || errors.Is(err, errIdle):
		return fail("fetch.timeout", raw)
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
		return i18n.NewError(err, "fetch.no_host", host)
	case errors.As(err, &verify), errors.As(err, &header), errors.As(err, &alert),
		errors.As(err, &hostname), errors.As(err, &authority), errors.As(err, &invalid):
		return i18n.NewError(err, "fetch.tls", host)
	case errors.Is(err, errTooManyRedirects):
		return i18n.NewError(err, "fetch.redirects", raw)
	}
	if reason := i18n.Reason(err); i18n.IsReason(reason) {
		return i18n.NewError(err, "fetch.fetch_failed", raw, reason)
	}
	return i18n.NewError(err, "fetch.no_connection", raw)
}

// Bytes reads at most max bytes of the response of raw.
func (c *Client) Bytes(ctx context.Context, raw string, max int64) ([]byte, error) {
	b, _, err := c.do(ctx, http.MethodGet, raw, nil, "")
	if err != nil {
		return nil, err
	}
	return c.readAll(ctx, b, raw, max)
}

func (c *Client) readAll(ctx context.Context, b *body, raw string, max int64) ([]byte, error) {
	defer b.Close()
	data, err := io.ReadAll(io.LimitReader(b, max+1))
	if err != nil {
		return nil, c.netErr(ctx, raw, err, false)
	}
	if int64(len(data)) > max {
		return nil, fail("fetch.too_big", raw)
	}
	return data, nil
}

// JSON decodes the JSON response of raw into v.
func (c *Client) JSON(ctx context.Context, raw string, v any) error {
	data, err := c.Bytes(ctx, raw, MaxJSON)
	if err != nil {
		return err
	}
	return Decode(raw, data, v)
}

// PostJSON sends body as JSON to raw and decodes the JSON response into v.
func (c *Client) PostJSON(ctx context.Context, raw string, body, v any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fetchFailed(raw, err)
	}
	b, _, err := c.do(ctx, http.MethodPost, raw, payload, "application/json")
	if err != nil {
		return err
	}
	data, err := c.readAll(ctx, b, raw, MaxJSON)
	if err != nil {
		return err
	}
	return Decode(raw, data, v)
}

// Decode reads the JSON document data, which came from raw, into v.
func Decode(raw string, data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fail("fetch.bad_response", raw, err.Error())
	}
	return nil
}

type countKey struct{}

// Counting is ctx for downloads that tell count the bytes of each piece that comes, if
// their size is known beforehand.
func Counting(ctx context.Context, count func(n int64)) context.Context {
	return context.WithValue(ctx, countKey{}, count)
}

// counter tells a function how much is written to it.
type counter func(n int64)

func (c counter) Write(p []byte) (int, error) {
	c(int64(len(p)))
	return len(p), nil
}

// Download saves the response of raw to path, reading at most max bytes. If
// sum is not empty it must be the hex digest of the content, made with h.
// It returns the digest. A response of another size than size (when not 0) is
// an error.
func (c *Client) Download(ctx context.Context, raw, path string, max, size int64, h hash.Hash, sum string) (string, error) {
	b, resp, err := c.do(ctx, http.MethodGet, raw, nil, "")
	if err != nil {
		return "", err
	}
	defer b.Close()
	if resp.ContentLength > max {
		return "", fail("fetch.too_big", raw)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", ioErr(path, err)
	}
	defer f.Close()
	to := []io.Writer{f, h}
	if count, ok := ctx.Value(countKey{}).(func(int64)); ok && size > 0 {
		to = append(to, counter(count))
	}
	n, err := io.Copy(io.MultiWriter(to...), io.LimitReader(b, max+1))
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return "", ioErr(path, err)
		}
		return "", c.netErr(ctx, raw, err, false)
	}
	if n > max {
		return "", fail("fetch.too_big", raw)
	}
	if err := f.Close(); err != nil {
		return "", ioErr(path, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if size != 0 && n != size || sum != "" && got != sum {
		return "", fail("fetch.checksum", raw)
	}
	return got, nil
}

func fail(key string, args ...string) error { return i18n.NewError(nil, key, args...) }

func ioErr(path string, err error) error {
	return i18n.NewError(err, "fetch.io", path, i18n.Reason(err))
}

// Status returns the HTTP status of a response other than 200 that made err, or
// 0 if err is not one.
func Status(err error) int {
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.Key != "fetch.http_status" || len(e.Msg.Args) != 2 {
		return 0
	}
	code, _ := strconv.Atoi(e.Msg.Args[1])
	return code
}
