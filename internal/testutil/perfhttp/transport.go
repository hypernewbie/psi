//go:build localperf

// Package perfhttp provides the in-memory HTTP transport shared by the local
// performance benchmarks. It has no network fallback: every request is served
// from the configured response data.
package perfhttp

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Transport is an in-memory http.RoundTripper for synthetic provider streams.
// It consumes and closes every request body, counts POST requests and body
// bytes, and returns a fresh response body for each call. Request payloads are
// retained only while a probe explicitly enables capture.
type Transport struct {
	// Status is the response status code; zero means 200 OK.
	Status int
	// NewBody returns a fresh response body for each request.
	NewBody func() io.ReadCloser
	// Err, when non-nil, is returned after the request body is consumed.
	Err error

	requests    int
	bodyBytes   int
	method      string
	capture     bool
	requestBody []byte
}

// New returns a transport that serves stream for every request.
func New(stream string) *Transport {
	return &Transport{NewBody: func() io.ReadCloser {
		return io.NopCloser(strings.NewReader(stream))
	}}
}

// NewScripted returns a transport whose fresh response body emits chunks and
// then readErr once, followed by EOF on later reads.
func NewScripted(chunks []string, readErr error) *Transport {
	return &Transport{NewBody: func() io.ReadCloser {
		fresh := append([]string(nil), chunks...)
		return &scriptedBody{chunks: fresh, err: readErr}
	}}
}

// Requests counts POST attempts, including those whose body could not be read.
func (t *Transport) Requests() int { return t.requests }

// BodyBytes returns the serialized request body bytes received.
func (t *Transport) BodyBytes() int { return t.bodyBytes }

// Method returns the method of the most recent request.
func (t *Transport) Method() string { return t.method }

// StartCapture records the next request body for fixture inspection.
func (t *Transport) StartCapture() {
	t.capture = true
	t.requestBody = nil
}

// EndCapture stops capture and returns the recorded request body.
func (t *Transport) EndCapture() []byte {
	t.capture = false
	raw := t.requestBody
	t.requestBody = nil
	return raw
}

// Reset clears counters and any captured request bytes.
func (t *Transport) Reset() {
	t.requests = 0
	t.bodyBytes = 0
	t.method = ""
	t.capture = false
	t.requestBody = nil
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.method = req.Method
	if req.Method == http.MethodPost {
		t.requests++
	}
	var raw []byte
	if req.Body != nil {
		data, readErr := io.ReadAll(req.Body)
		closeErr := req.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		raw = data
		t.bodyBytes += len(data)
	}
	if t.capture {
		t.requestBody = append(t.requestBody[:0], raw...)
	}
	if t.Err != nil {
		return nil, t.Err
	}
	status := t.Status
	if status == 0 {
		status = http.StatusOK
	}
	if t.NewBody == nil {
		return nil, errors.New("perfhttp transport has no response body")
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:          t.NewBody(),
		ContentLength: -1,
		Request:       req,
	}, nil
}

type scriptedBody struct {
	chunks []string
	err    error
}

func (b *scriptedBody) Read(p []byte) (int, error) {
	for len(b.chunks) > 0 {
		if b.chunks[0] == "" {
			b.chunks = b.chunks[1:]
			continue
		}
		n := copy(p, b.chunks[0])
		if n == len(b.chunks[0]) {
			b.chunks = b.chunks[1:]
		} else {
			b.chunks[0] = b.chunks[0][n:]
		}
		return n, nil
	}
	if b.err != nil {
		err := b.err
		b.err = nil
		return 0, err
	}
	return 0, io.EOF
}

func (b *scriptedBody) Close() error { return nil }
