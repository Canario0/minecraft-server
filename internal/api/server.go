package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const (
	maxBody       = 64 << 10
	maxHeaders    = 16 << 10
	headerTimeout = 10 * time.Second
	bodyTimeout   = 10 * time.Second
)

// Backend does what the requests ask for. user is the account of whoever asks,
// according to the kernel. The methods are called concurrently. An *Error
// chooses the status of the response; see writeError for the others.
type Backend interface {
	Status() Status
	Start(user string) error
	Stop(user string) error
	Restart(user string) error
	Kill(user string) error
	Command(user, line string) ([]string, error)
	// Setup calls on from its own goroutine only. ctx ends if the client leaves.
	Setup(ctx context.Context, user string, r SetupRequest, on func(Progress)) error
}

type commandRequest struct {
	Line string `json:"line"`
}

type commandResponse struct {
	Lines []string `json:"lines"`
}

type errorResponse struct {
	Errors []i18n.Message `json:"errors"`
}

// NewServer returns the server of the API, for a Unix socket. It has no limit on
// the time of a whole exchange, because some answers take minutes.
func NewServer(b Backend, logger *log.Logger) *http.Server {
	return &http.Server{
		Handler:                      &handler{b: b, log: logger, bodyTimeout: bodyTimeout},
		ConnContext:                  withPeer,
		ErrorLog:                     logger,
		ReadHeaderTimeout:            headerTimeout,
		IdleTimeout:                  time.Minute,
		MaxHeaderBytes:               maxHeaders,
		DisableGeneralOptionsHandler: true, // it would answer without our header
	}
}

type handler struct {
	b           Backend
	log         *log.Logger
	bodyTimeout time.Duration
}

// request is one that passed the common checks.
type request struct {
	*http.Request
	user string
	body []byte
}

type route struct {
	method string
	serve  func(*handler, *response, *request) error
}

var routes = map[string]route{
	"/v1/status":  {"GET", (*handler).status},
	"/v1/start":   {"POST", action(Backend.Start)},
	"/v1/stop":    {"POST", action(Backend.Stop)},
	"/v1/restart": {"POST", action(Backend.Restart)},
	"/v1/kill":    {"POST", action(Backend.Kill)},
	"/v1/command": {"POST", (*handler).command},
	"/v1/setup":   {"POST", (*handler).setup},
}

// response remembers whether the answer has begun.
type response struct {
	http.ResponseWriter
	begun bool
}

func (w *response) WriteHeader(code int) {
	w.begun = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *response) Write(p []byte) (int, error) {
	w.begun = true
	return w.ResponseWriter.Write(p)
}

// Unwrap is for http.ResponseController.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (h *handler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w := &response{ResponseWriter: rw}
	w.Header().Set(protocolHeader, strconv.Itoa(Protocol))
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		LogPanic(h.log, fmt.Sprintf("%s %q", r.Method, r.URL.Path), v)
		if w.begun {
			panic(http.ErrAbortHandler) // cut the connection, or it would look complete
		}
		writeError(w, Fail(http.StatusInternalServerError, "api.internal"))
	}()
	if err := h.route(w, r); err != nil {
		writeError(w, err)
	}
}

// LogPanic writes a panic that was recovered in this goroutine, and where it was.
// Each line is an entry of its own, because the logger may not allow line breaks.
func LogPanic(l *log.Logger, where string, v any) {
	l.Printf("panic in %s: %v", where, v)
	for line := range strings.Lines(string(debug.Stack())) {
		l.Print(line)
	}
}

func (h *handler) route(w *response, r *http.Request) error {
	// For the whole body, also if we refuse the request without looking at it:
	// net/http reads what is left of it before it answers.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.bodyTimeout))
	if r.Header.Get(protocolHeader) != strconv.Itoa(Protocol) {
		return &Error{Code: http.StatusBadRequest, Msgs: Messages(ErrProtocol)}
	}
	rt, ok := routes[r.URL.Path]
	if !ok {
		return Fail(http.StatusNotFound, "api.not_found", r.URL.Path)
	}
	if r.Method != rt.method {
		w.Header().Set("Allow", rt.method)
		return Fail(http.StatusMethodNotAllowed, "api.method", r.URL.Path, r.Method)
	}
	who, ok := r.Context().Value(peerKey{}).(peer)
	if !ok || who.err != nil {
		h.log.Printf("unknown peer: %v", who.err)
		return Fail(http.StatusForbidden, "api.unknown_peer")
	}
	body, err := h.readBody(w, r)
	if err != nil {
		return err
	}
	return rt.serve(h, w, &request{Request: r, user: accountName(who.uid), body: body})
}

func (h *handler) readBody(w *response, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return nil, Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	if err != nil {
		return nil, Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	// There is nothing left to read, and it would cancel a long request.
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	return body, nil
}

func (r *request) decode(v any) error {
	if err := json.Unmarshal(r.body, v); err != nil {
		return Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v) // it fails only if the client left
}

// writeError answers with the status of err if it is an *Error. Any other with a
// translation is a request that the server cannot fulfil in its current state.
func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var e *Error
	if errors.As(err, &e) {
		code = e.Code
	} else if translatable(err) {
		code = http.StatusConflict
	}
	writeJSON(w, code, errorResponse{Errors: Messages(err)})
}

func action(do func(Backend, string) error) func(*handler, *response, *request) error {
	return func(h *handler, w *response, r *request) error {
		if err := do(h.b, r.user); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
}

func (h *handler) status(w *response, r *request) error {
	writeJSON(w, http.StatusOK, h.b.Status())
	return nil
}

func (h *handler) command(w *response, r *request) error {
	var req commandRequest
	if err := r.decode(&req); err != nil {
		return err
	}
	lines, err := h.b.Command(r.user, req.Line)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, commandResponse{Lines: append([]string{}, lines...)})
	return nil
}

func (h *handler) setup(w *response, r *request) error {
	var req SetupRequest
	if err := r.decode(&req); err != nil {
		return err
	}
	enc, rc := json.NewEncoder(w), http.NewResponseController(w)
	send := func(p Progress) {
		if !w.begun {
			w.Header().Set("Content-Type", "application/x-ndjson")
		}
		enc.Encode(p)
		rc.Flush()
	}
	err := h.b.Setup(r.Context(), r.user, req, send)
	if err != nil && !w.begun {
		return err // with its own status
	}
	msgs := Messages(err)
	for i, m := range msgs {
		send(Progress{Error: m, Done: i == len(msgs)-1})
	}
	if err == nil {
		send(Progress{Done: true})
	}
	return nil
}
