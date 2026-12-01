package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNoRetriesForAnyStageOrFailure(t *testing.T) {
	for i, stage := range []string{"init", "begin", "poll"} {
		for _, kind := range []string{"network", "deadline", "http", "api", "protocol", "body read"} {
			t.Run(stage+"/"+kind, func(t *testing.T) {
				steps := standardSteps()
				want := ProtocolError
				switch kind {
				case "network", "deadline", "body read":
					cause := errors.New("https://private.test?nonce-private secret-private")
					if kind == "deadline" {
						cause = context.DeadlineExceeded
					}
					if kind == "body read" {
						steps[i].reader = &failingBody{err: cause}
					} else {
						steps[i].err = cause
					}
					want = TransportError
					if kind == "deadline" {
						want = RequestTimeout
					}
					if stage == "init" {
						want = InitOutcomeUnknown
					} else if stage == "begin" {
						want = BeginOutcomeUnknown
					}
				case "http":
					steps[i].status = 503
					steps[i].body = "secret-private"
					want = HTTPError
				case "api":
					steps[i].body = `{"errcode":123,"errmsg":"secret-private"}`
					want = APIError
				case "protocol":
					steps[i].body = "secret-private"
				}
				h := newHarness(t, steps[:i+1]...)
				_, err := h.client.Register(context.Background(), h.options())
				typed := assertError(t, err, want, stage)
				if kind == "http" && typed.HTTPStatus != 503 {
					t.Fatal("HTTP status not preserved")
				}
				if kind == "api" && (typed.ServerCode == nil || *typed.ServerCode != 123) {
					t.Fatal("safe server code not preserved")
				}
				if len(h.calls) != i+1 {
					t.Fatal("request retried")
				}
				assertNoSensitiveError(t, err)
			})
		}
	}
}

type failingBody struct {
	err    error
	closed bool
}

func (b *failingBody) Read([]byte) (int, error) { return 0, b.err }
func (b *failingBody) Close() error             { b.closed = true; return nil }

func assertNoSensitiveError(t *testing.T, err error, extra ...string) {
	t.Helper()
	b, marshalErr := json.Marshal(err)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	secrets := append([]string{"nonce-private", "device-private", "user-private", "secret-private", "private-link", "private.test", "fail_reason", "errmsg"}, extra...)
	for _, text := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), string(b)} {
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Fatal("sensitive error content leaked")
			}
		}
	}
}

func TestCallbacksErrorPanicAndNoSuccessBeforeValidation(t *testing.T) {
	for _, which := range []string{"qr", "state"} {
		for _, panics := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/panic=%v", which, panics), func(t *testing.T) {
				h := newHarness(t, standardSteps()...)
				opts := h.options()
				callback := func() error {
					if panics {
						panic("secret-private")
					}
					return errors.New("nonce-private device-private secret-private")
				}
				if which == "qr" {
					opts.OnQRCode = func(QRCode) error { return callback() }
				} else {
					opts.OnState = func(State) error { return callback() }
				}
				creds, err := h.client.Register(context.Background(), opts)
				assertError(t, err, CallbackError, "callback")
				assertNoSensitiveError(t, err)
				if creds != nil || (which == "qr" && len(h.calls) != 2) {
					t.Fatal("callback failure continued")
				}
			})
		}
	}
	h := newHarness(t, standardSteps()...)
	opts := h.options()
	opts.OnState = nil
	if _, err := h.client.Register(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialsRepresentationsAreRedacted(t *testing.T) {
	creds := Credentials{ClientID: "client-private", ClientSecret: "secret-private", AgentID: "agent-private", RobotCode: "robot-private", UnifiedAppID: "app-private", RobotName: "name-private", UserID: "staff-private", CorpID: "corp-private", DeviceCode: "device-private", Mode: HTTPS}
	for _, value := range []any{creds, &creds, []Credentials{creds}, map[string]any{"result": &creds}} {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{fmt.Sprintf("%v", value), fmt.Sprintf("%+v", value), fmt.Sprintf("%#v", value), fmt.Sprintf("%s", value), string(b)} {
			if strings.Contains(text, "private") || !strings.Contains(text, "REDACTED") {
				t.Fatal("credential representation was not redacted")
			}
		}
	}
	if creds.ClientSecret != "secret-private" {
		t.Fatal("host field access must remain available")
	}
}

// The device code delivered by a real registration is session-sensitive and
// must be redacted as a whole with the credentials, not just by field tags.
func TestRegisteredDeviceCodeIsRedacted(t *testing.T) {
	h := newHarness(t, standardSteps()...)
	creds, err := h.client.Register(context.Background(), h.options())
	if err != nil || creds.DeviceCode != "device-private" {
		t.Fatalf("device code missing from result: %v", err)
	}
	for _, value := range []any{creds, *creds, []Credentials{*creds}, map[string]any{"result": creds}, map[string]any{"result": *creds}} {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{fmt.Sprintf("%v", value), fmt.Sprintf("%+v", value), fmt.Sprintf("%#v", value), fmt.Sprintf("%s", value), creds.String(), creds.GoString(), string(b)} {
			if strings.Contains(text, "device-private") || !strings.Contains(text, "REDACTED") {
				t.Fatalf("device code representation was not redacted: %s", text)
			}
		}
	}
	if creds.DeviceCode != "device-private" {
		t.Fatal("host field access must remain available")
	}
}

func TestFetchRobotNameFailureClassesWithoutRetry(t *testing.T) {
	for _, kind := range []string{"network", "request timeout", "body read", "body read timeout", "http", "redirect", "api", "protocol", "trailing json", "oversized body"} {
		t.Run(kind, func(t *testing.T) {
			s := step{stage: "poll", body: renamedJSON}
			want := ProtocolError
			var reader *failingBody
			switch kind {
			case "network":
				s.err = errors.New("https://private.test?device-private secret-private")
				want = TransportError
			case "request timeout":
				s.err = context.DeadlineExceeded
				want = RequestTimeout
			case "body read":
				reader = &failingBody{err: errors.New("device-private secret-private")}
				want = TransportError
			case "body read timeout":
				reader = &failingBody{err: context.DeadlineExceeded}
				want = RequestTimeout
			case "http":
				s.status, s.body = 503, "secret-private"
				want = HTTPError
			case "redirect":
				s.status = 302
				want = HTTPError
			case "api":
				s.body = `{"errcode":123,"errmsg":"secret-private"}`
				want = APIError
			case "protocol":
				s.body = "secret-private"
			case "trailing json":
				s.body = renamedJSON + ` {"status":"SUCCESS"}`
			case "oversized body":
				s.reader = &trackingBody{remaining: 2 << 20}
			}
			if reader != nil {
				s.reader = reader
			}
			h := newHarness(t, s)
			if kind == "redirect" {
				original := h.client.http.Transport
				h.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					response, err := original.RoundTrip(r)
					if response != nil && response.StatusCode == 302 {
						response.Header.Set("Location", "https://untrusted.test/steal?device-private")
					}
					return response, err
				})
			}
			name, err := h.client.FetchRobotName(context.Background(), "device-private")
			typed := assertError(t, err, want, "poll")
			if name != "" || !reflect.DeepEqual(h.calls, []string{"poll"}) || len(h.waits) != 0 {
				t.Fatal("failure returned a name or was retried")
			}
			switch kind {
			case "http", "redirect":
				if typed.HTTPStatus != s.status {
					t.Fatal("HTTP status not preserved")
				}
			case "api":
				if typed.ServerCode == nil || *typed.ServerCode != 123 {
					t.Fatal("safe server code not preserved")
				}
			case "body read", "body read timeout":
				if !reader.closed {
					t.Fatal("failed body not closed")
				}
			}
			assertNoSensitiveError(t, err)
		})
	}
}

// deadlineOnDemand is a context whose Done channel closes with
// context.DeadlineExceeded only when expire is called. It models a caller
// deadline that passes mid-request without a real timer or sleep; Done is a
// plain channel, so children are propagated by a watcher goroutine.
type deadlineOnDemand struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (d *deadlineOnDemand) Done() <-chan struct{} { return d.done }
func (d *deadlineOnDemand) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (d *deadlineOnDemand) expire() { d.once.Do(func() { close(d.done) }) }

func TestFetchRobotNameCancellationAndTimeouts(t *testing.T) {
	t.Run("cancelled during request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h := newHarness(t, step{stage: "poll", body: renamedJSON, check: func(r *http.Request, _ map[string]any) {
			cancel()
			<-r.Context().Done()
		}})
		_, err := h.client.FetchRobotName(ctx, "device-private")
		assertError(t, err, Aborted, "poll")
		if len(h.calls) != 1 {
			t.Fatal("cancelled request was retried")
		}
	})
	t.Run("caller deadline during request", func(t *testing.T) {
		ctx := &deadlineOnDemand{Context: context.Background(), done: make(chan struct{})}
		h := newHarness(t, step{stage: "poll", body: renamedJSON, check: func(r *http.Request, _ map[string]any) {
			ctx.expire()
			<-r.Context().Done()
		}})
		_, err := h.client.FetchRobotName(ctx, "device-private")
		assertError(t, err, Timeout, "poll")
		if len(h.calls) != 1 {
			t.Fatal("deadline-exceeded request was retried")
		}
	})
	t.Run("real request timeout", func(t *testing.T) {
		// No session budget exists here, so the request timeout must be
		// REQUEST_TIMEOUT rather than the session-level TIMEOUT.
		calls := 0
		client, err := NewClient(Config{
			RequestTimeout: time.Nanosecond,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		name, err := client.FetchRobotName(context.Background(), "device-private")
		assertError(t, err, RequestTimeout, "poll")
		if name != "" || calls != 1 {
			t.Fatal("expired request was retried or returned a name")
		}
		assertNoSensitiveError(t, err)
	})
	t.Run("parent deadline caps the request", func(t *testing.T) {
		// A caller deadline shorter than the request timeout bounds the
		// request; the deadline is not reached before the response arrives.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h := newHarness(t, step{stage: "poll", body: renamedJSON, check: func(r *http.Request, _ map[string]any) {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) > 5*time.Second {
				t.Fatal("request deadline not capped by the caller")
			}
		}})
		if _, err := h.client.FetchRobotName(ctx, "device-private"); err != nil {
			t.Fatal(err)
		}
		if len(h.calls) != 1 {
			t.Fatal("unexpected request count")
		}
	})
}

func TestCancellationAtEachRequestAndDuringWait(t *testing.T) {
	for i, stage := range []string{"init", "begin", "poll"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			steps := standardSteps()
			steps[i].check = func(r *http.Request, _ map[string]any) {
				cancel()
				<-r.Context().Done()
			}
			h := newHarness(t, steps[:i+1]...)
			_, err := h.client.Register(ctx, h.options())
			assertError(t, err, Aborted, stage)
		})
	}
	h := newHarness(t, standardSteps()[:2]...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.client.wait = func(waitCtx context.Context, _ time.Duration) error {
		cancel()
		<-waitCtx.Done()
		return waitCtx.Err()
	}
	_, err := h.client.Register(ctx, h.options())
	assertError(t, err, Aborted, "poll")
	if len(h.calls) != 2 || len(h.states) != 0 {
		t.Fatal("cancelled wait sent poll or fabricated state")
	}
}

func TestCallbacksConsumeBudgetAndCheckCancellation(t *testing.T) {
	for _, which := range []string{"qr", "state"} {
		for _, cancelLocal := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cancel=%v", which, cancelLocal), func(t *testing.T) {
				h := newHarness(t, standardSteps()...)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				opts := h.options()
				action := func() error {
					if cancelLocal {
						cancel()
					} else {
						h.clock.advance(121 * time.Second)
					}
					return nil
				}
				if which == "qr" {
					opts.OnQRCode = func(QRCode) error { return action() }
				} else {
					opts.OnState = func(State) error { return action() }
				}
				creds, err := h.client.Register(ctx, opts)
				want := Timeout
				if cancelLocal {
					want = Aborted
				}
				assertError(t, err, want, "callback")
				if creds != nil || (which == "qr" && len(h.calls) != 2) {
					t.Fatal("callback budget/cancellation ignored")
				}
			})
		}
	}
}

func TestBudgetsTTLAndConservativeQRTime(t *testing.T) {
	t.Run("nonce expired in init network", func(t *testing.T) {
		steps := standardSteps()[:1]
		steps[0].delay = 60 * time.Second
		h := newHarness(t, steps...)
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, Timeout, "begin")
		if len(h.calls) != 1 {
			t.Fatal("expired nonce sent to begin")
		}
	})
	t.Run("total budget expires in init", func(t *testing.T) {
		steps := standardSteps()[:1]
		steps[0].delay = time.Second
		h := newHarness(t, steps...)
		opts := h.options()
		opts.Timeout = time.Second
		_, err := h.client.Register(context.Background(), opts)
		assertError(t, err, Timeout, "init")
	})
	t.Run("device TTL expires in begin", func(t *testing.T) {
		steps := standardSteps()[:2]
		steps[1].delay = 120 * time.Second
		h := newHarness(t, steps...)
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, Timeout, "callback")
		if len(h.qr) != 0 {
			t.Fatal("expired QR delivered")
		}
	})
	t.Run("network consumes device TTL", func(t *testing.T) {
		steps := standardSteps()
		steps[1].delay = 1500 * time.Millisecond
		h := newHarness(t, steps...)
		start := h.clock.now()
		_, err := h.client.Register(context.Background(), h.options())
		if err != nil || h.qr[0].ExpiresIn != 118 || h.qr[0].ExpiresAt != start.Add(120*time.Second).UnixMilli() {
			t.Fatal("TTL was reset after network latency")
		}
	})
	t.Run("short total wait does not poll", func(t *testing.T) {
		h := newHarness(t, standardSteps()[:2]...)
		opts := h.options()
		opts.Timeout = 1500 * time.Millisecond
		_, err := h.client.Register(context.Background(), opts)
		assertError(t, err, Timeout, "poll")
		if h.qr[0].ExpiresIn != 1 || !reflect.DeepEqual(h.waits, []time.Duration{1500 * time.Millisecond}) || len(h.states) != 0 {
			t.Fatal("short total budget not enforced conservatively")
		}
	})
	t.Run("less than one second QR", func(t *testing.T) {
		h := newHarness(t, standardSteps()[:2]...)
		opts := h.options()
		opts.Timeout = 500 * time.Millisecond
		_, err := h.client.Register(context.Background(), opts)
		assertError(t, err, Timeout, "poll")
		if h.qr[0].ExpiresIn != 0 {
			t.Fatal("remaining seconds were rounded up")
		}
	})
	t.Run("device TTL wins over longer total", func(t *testing.T) {
		steps := standardSteps()[:2]
		steps[1].body = mutateJSON(t, beginJSON, "expires_in", 1, false)
		h := newHarness(t, steps...)
		opts := h.options()
		opts.Timeout = 4 * time.Hour
		_, err := h.client.Register(context.Background(), opts)
		assertError(t, err, Timeout, "poll")
		if h.qr[0].ExpiresIn != 1 || !reflect.DeepEqual(h.waits, []time.Duration{time.Second}) {
			t.Fatal("device TTL ignored")
		}
	})
	t.Run("poll latency consumes budget", func(t *testing.T) {
		steps := standardSteps()
		steps[2].delay = 118 * time.Second
		h := newHarness(t, steps...)
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, Timeout, "poll")
		if len(h.states) != 0 {
			t.Fatal("late success notified")
		}
	})
	t.Run("default total budget is finite", func(t *testing.T) {
		steps := standardSteps()[:1]
		steps[0].delay = 2 * time.Hour
		h := newHarness(t, steps...)
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, Timeout, "init")
	})
}

func TestRealContextDeadlinesWithoutSleeping(t *testing.T) {
	for _, stage := range []string{"init", "begin", "poll"} {
		for _, totalLimited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/total=%v", stage, totalLimited), func(t *testing.T) {
				h := newHarness(t, standardSteps()...)
				original := h.client.http.Transport
				h.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/"+stage) {
						// A pre-expired child context models a deadline-aware transport
						// without a real sleep. The request deadline is still asserted.
						deadline, ok := r.Context().Deadline()
						if !ok || time.Until(deadline) > time.Second {
							t.Fatal("request deadline not capped")
						}
						return nil, context.DeadlineExceeded
					}
					return original.RoundTrip(r)
				})
				h.client.requestTimeout = time.Second
				opts := h.options()
				if totalLimited {
					opts.Timeout = 500 * time.Millisecond
					// Make room for the first poll while preserving the shorter total.
					h.client.wait = func(context.Context, time.Duration) error { return nil }
				}
				_, err := h.client.Register(context.Background(), opts)
				want := RequestTimeout
				if stage == "init" {
					want = InitOutcomeUnknown
				} else if stage == "begin" {
					want = BeginOutcomeUnknown
				}
				if totalLimited {
					want = Timeout
				}
				assertError(t, err, want, stage)
			})
		}
	}
	t.Run("parent deadline caps QR and requests", func(t *testing.T) {
		h := newHarness(t, standardSteps()...)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		opts := h.options()
		deadline, _ := ctx.Deadline()
		opts.OnQRCode = func(qr QRCode) error {
			if qr.ExpiresIn > 30 || qr.ExpiresIn < 28 {
				t.Fatal("parent deadline not reflected in QR budget")
			}
			// Runtime deadlines must not use the injected 2040 wall clock.
			if time.Until(deadline) > 31*time.Second {
				t.Fatal("unexpected parent deadline")
			}
			cancel()
			return nil
		}
		_, err := h.client.Register(ctx, opts)
		assertError(t, err, Aborted, "callback")
	})
}

func TestBoundedResponseBodyAndClose(t *testing.T) {
	for _, stage := range []string{"init", "begin", "poll"} {
		index := map[string]int{"init": 0, "begin": 1, "poll": 2}[stage]
		steps := standardSteps()
		body := &trackingBody{remaining: 2 << 20}
		steps[index].reader = body
		h := newHarness(t, steps[:index+1]...)
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, ProtocolError, stage)
		if !body.closed || body.read != (1<<20)+1 {
			t.Fatal("body limit or close not enforced")
		}
	}
	t.Run("custom response limit", func(t *testing.T) {
		h := newHarness(t, step{stage: "init", body: initJSON})
		h.client.maxBody = 10
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, ProtocolError, "init")
	})
	t.Run("body read failure closed", func(t *testing.T) {
		body := &failingBody{err: errors.New("secret-private")}
		h := newHarness(t, step{stage: "init", reader: body})
		_, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, InitOutcomeUnknown, "init")
		if !body.closed {
			t.Fatal("failed body not closed")
		}
	})
}

type trackingBody struct {
	remaining int
	read      int
	closed    bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.remaining)
	for i := 0; i < n; i++ {
		p[i] = 'x'
	}
	b.remaining -= n
	b.read += n
	return n, nil
}
func (b *trackingBody) Close() error { b.closed = true; return nil }

func TestNoRedirects(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for index, stage := range []string{"init", "begin", "poll"} {
			t.Run(fmt.Sprintf("%d/%s", status, stage), func(t *testing.T) {
				steps := standardSteps()
				steps[index].status = status
				h := newHarness(t, steps[:index+1]...)
				original := h.client.http.Transport
				h.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					response, err := original.RoundTrip(r)
					if response != nil && response.StatusCode == status {
						response.Header.Set("Location", "https://untrusted.test/steal?device-private")
					}
					return response, err
				})
				_, err := h.client.Register(context.Background(), h.options())
				typed := assertError(t, err, HTTPError, stage)
				if typed.HTTPStatus != status || len(h.calls) != index+1 {
					t.Fatal("redirect followed")
				}
				assertNoSensitiveError(t, err)
			})
		}
	}
}

func TestUnknownStateAndSafeTerminalErrors(t *testing.T) {
	for _, status := range []string{"UNKNOWN", "waiting", "secret-private", "FAIL", "EXPIRED"} {
		steps := standardSteps()
		steps[2].body = fmt.Sprintf(`{"errcode":0,"status":%q,"fail_reason":"secret-private","errmsg":"nonce-private"}`, status)
		h := newHarness(t, steps...)
		_, err := h.client.Register(context.Background(), h.options())
		want := ProtocolError
		if status == "FAIL" {
			want = RegistrationFailed
		} else if status == "EXPIRED" {
			want = SessionExpired
		}
		assertError(t, err, want, "poll")
		assertNoSensitiveError(t, err)
	}
}

func TestConcurrentSessionsOnOneClient(t *testing.T) {
	var requests atomic.Int32
	client, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			requests.Add(1)
			body := successJSON
			if strings.HasSuffix(r.URL.Path, "/init") {
				body = initJSON
			} else if strings.HasSuffix(r.URL.Path, "/begin") {
				body = beginJSON
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
		Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Register(context.Background(), Options{OnQRCode: func(QRCode) error { return nil }})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if requests.Load() != 24 {
		t.Fatal("unexpected request count")
	}
}

func TestDefaultTransportDoesNotEnableHiddenRetries(t *testing.T) {
	client, err := NewClient(Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	transport, ok := client.http.Transport.(*http.Transport)
	if !ok || transport.ForceAttemptHTTP2 || transport.TLSNextProto == nil || len(transport.TLSNextProto) != 0 {
		t.Fatal("default transport could enable transparent HTTP/2 stream retries")
	}
	if client.requestTimeout != 15*time.Second || client.maxBody != 1<<20 || client.http.CheckRedirect == nil {
		t.Fatal("unsafe client defaults")
	}
}

func TestDefaultWaitCancellationAndImmediateTimer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal("default wait ignored cancellation")
	}
	if err := waitContext(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
}

func TestActualRequestContextDeadline(t *testing.T) {
	calls := 0
	client, err := NewClient(Config{
		RequestTimeout: time.Nanosecond,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			<-r.Context().Done()
			return nil, r.Context().Err()
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Register(context.Background(), Options{OnQRCode: func(QRCode) error { return nil }})
	assertError(t, err, InitOutcomeUnknown, "init")
	if calls > 1 {
		t.Fatal("expired request was retried")
	}
}

func TestNullSuccessModeRejected(t *testing.T) {
	steps := standardSteps()
	steps[2].body = mutateJSON(t, successJSON, "mode", nil, false)
	h := newHarness(t, steps...)
	_, err := h.client.Register(context.Background(), h.options())
	assertError(t, err, ProtocolError, "poll")
	if len(h.states) != 0 {
		t.Fatal("null mode notified success")
	}
}

func TestNumericZeroDoesNotCoerceBooleansOrUnderflow(t *testing.T) {
	for _, zero := range []string{"0", "-0", "0.0", "0e9999"} {
		steps := standardSteps()
		steps[0].body = strings.Replace(initJSON, `"errcode":0`, `"errcode":`+zero, 1)
		h := newHarness(t, steps...)
		if _, err := h.client.Register(context.Background(), h.options()); err != nil {
			t.Fatal(err)
		}
	}
}
