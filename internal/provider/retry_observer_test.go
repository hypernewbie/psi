package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetryObserverReportsTheExistingBackoffBeforeRetry(t *testing.T) {
	var observed []RetryInfo
	calls := 0
	response, err := sendWithRetryObserved(context.Background(), 2, func(info RetryInfo) { observed = append(observed, info) }, func() (*Response, error) {
		calls++
		if calls == 1 {
			return nil, &ProviderError{Kind: ErrRateLimit, RetryAfter: time.Millisecond}
		}
		return &Response{Text: "ok"}, nil
	})
	if err != nil || response == nil || response.Text != "ok" || calls != 2 {
		t.Fatalf("response=%+v calls=%d err=%v", response, calls, err)
	}
	if len(observed) != 1 || observed[0].Attempt != 1 || observed[0].Maximum != 2 || observed[0].Delay != time.Millisecond || observed[0].Class != string(ErrRateLimit) {
		t.Fatalf("retry observer=%+v", observed)
	}
}

func TestAttemptDurationExcludesFailedAttemptsAndBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		resp, err := sendWithRetry(t.Context(), 1, func() (*Response, error) {
			calls++
			// These timers run on the synctest virtual clock.
			if calls == 1 {
				<-time.After(time.Second)
				return nil, &ProviderError{Kind: ErrRateLimit, RetryAfter: 10 * time.Second}
			}
			<-time.After(2 * time.Second)
			return &Response{Text: "ok"}, nil
		})
		if err != nil || resp.AttemptDuration != 2*time.Second {
			t.Fatalf("want only the successful two-second attempt: response=%+v err=%v", resp, err)
		}
	})
}

func TestRetryObserverDoesNotReportFinalOrNonRetryableErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "final attempt", err: &ProviderError{Kind: ErrRateLimit, RetryAfter: time.Millisecond}},
		{name: "auth", err: &ProviderError{Kind: ErrAuth}},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, reports := 0, 0
			_, err := sendWithRetryObserved(context.Background(), 0, func(RetryInfo) { reports++ }, func() (*Response, error) {
				calls++
				return nil, test.err
			})
			if err == nil || calls != 1 || reports != 0 {
				t.Fatalf("err=%v calls=%d observer reports=%d", err, calls, reports)
			}
		})
	}
}

func TestAnthropicHTTPRetryReportsRealDelayAndAttempt(t *testing.T) {
	client, bodies := newAnthropicCacheClient(t, 1, func(w http.ResponseWriter, attempt int) {
		if attempt == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"rate_limit_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, betaTestStream)
	})
	var observed []RetryInfo
	client.SetRetryObserver(func(info RetryInfo) { observed = append(observed, info) })
	response, err := client.Send(t.Context(), anthropicCacheRequest(), nil)
	if err != nil || response == nil || response.Text != "synthetic answer" {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	requests := bodies(2)
	var body map[string]any
	if err := json.Unmarshal(requests[0], &body); err != nil {
		t.Fatal(err)
	}
	message := cacheTestObjects(t, body, "messages", 1)[0]
	assertShortCacheMarker(t, cacheTestObjects(t, message, "content", 1)[0])
	if !bytes.Equal(requests[0], requests[1]) {
		t.Fatal("Anthropic retry changed the request bytes")
	}
	want := RetryInfo{Attempt: 1, Maximum: 1, Delay: 500 * time.Millisecond, Class: string(ErrRateLimit)}
	if len(observed) != 1 || observed[0] != want {
		t.Fatalf("Anthropic retry info = %+v, want [%+v]", observed, want)
	}
}

func TestCodexHTTPRetryReportsRealDelayAndAttempt(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"rate_limit_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, codexTextStream("ok"))
	}))
	defer server.Close()
	client := NewCodexClient(server.URL, writeCodexAuth(t, false), 1, time.Second)
	defer client.CloseIdle()
	observed := make(chan RetryInfo, 2)
	client.SetRetryObserver(func(info RetryInfo) { observed <- info })
	response, err := client.Send(context.Background(), Request{Model: testCodexModel(), Thinking: "xhigh"}, nil)
	if err != nil || response == nil || response.Text != "ok" || calls.Load() != 2 {
		t.Fatalf("response=%+v calls=%d err=%v", response, calls.Load(), err)
	}
	info := <-observed
	if info.Attempt != 1 || info.Maximum != 1 || info.Delay != 500*time.Millisecond || info.Class != string(ErrRateLimit) {
		t.Fatalf("Codex retry info=%+v", info)
	}
}
