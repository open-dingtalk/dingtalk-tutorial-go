package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const initJSON = `{"errcode":0,"nonce":"nonce-private","expires_in":60}`
const beginJSON = `{"errcode":0,"device_code":"device-private","user_code":"user-private","verification_uri":"https://example.test/verify","verification_uri_complete":"https://example.test/verify?private-link","expires_in":120,"interval":2}`
const successJSON = `{"errcode":0,"status":"SUCCESS","client_id":"client-private","client_secret":"secret-private","agent_id":"000123","robot_code":"robot-private","unified_app_id":"000456"}`

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}
func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type step struct {
	stage  string
	body   string
	status int
	err    error
	delay  time.Duration
	check  func(*http.Request, map[string]any)
	reader io.ReadCloser
}

type harness struct {
	t        *testing.T
	clock    *fakeClock
	client   *Client
	steps    []step
	calls    []string
	bodies   []map[string]any
	waits    []time.Duration
	events   []string
	qr       []QRCode
	states   []State
	inFlight bool
}

func newHarness(t *testing.T, steps ...step) *harness {
	t.Helper()
	h := &harness{t: t, clock: &fakeClock{t: time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)}, steps: steps}
	client, err := NewClient(Config{
		Now: h.clock.now,
		Wait: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("wait context has no deadline")
			}
			h.waits = append(h.waits, d)
			h.events = append(h.events, "wait")
			h.clock.advance(d)
			return nil
		},
		Transport: roundTripFunc(h.roundTrip),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.client = client
	return h
}

func (h *harness) roundTrip(r *http.Request) (*http.Response, error) {
	h.t.Helper()
	if h.inFlight {
		h.t.Fatal("overlapping HTTP requests")
	}
	h.inFlight = true
	defer func() { h.inFlight = false }()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 16*time.Second {
		h.t.Fatal("missing or excessive request deadline")
	}
	i := len(h.calls)
	if i >= len(h.steps) {
		h.t.Fatal("unexpected request (possible retry)")
	}
	s := h.steps[i]
	if r.Method != "POST" || r.URL.String() != baseURL+"/app/registration/"+s.stage {
		h.t.Fatal("wrong request method or endpoint")
	}
	if r.GetBody != nil || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-Idempotency-Key") != "" {
		h.t.Fatal("request is replayable by the HTTP transport")
	}
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
		h.t.Fatal("wrong JSON headers")
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		h.t.Fatal(err)
	}
	r.Body.Close()
	h.calls = append(h.calls, s.stage)
	h.bodies = append(h.bodies, body)
	h.events = append(h.events, s.stage)
	if s.check != nil {
		s.check(r, body)
	}
	h.clock.advance(s.delay)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if s.err != nil {
		return nil, s.err
	}
	status := s.status
	if status == 0 {
		status = 200
	}
	reader := s.reader
	if reader == nil {
		reader = io.NopCloser(strings.NewReader(s.body))
	}
	return &http.Response{StatusCode: status, Body: reader, Header: make(http.Header), Request: r}, nil
}

func (h *harness) options() Options {
	return Options{
		OnQRCode: func(qr QRCode) error { h.qr = append(h.qr, qr); return nil },
		OnState:  func(s State) error { h.states = append(h.states, s); return nil },
	}
}

func standardSteps() []step {
	return []step{{stage: "init", body: initJSON}, {stage: "begin", body: beginJSON}, {stage: "poll", body: successJSON}}
}

func assertError(t *testing.T, err error, code Code, stage string) *Error {
	t.Helper()
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != code || typed.Stage != stage {
		t.Fatalf("got %v, want %s at %s", err, code, stage)
	}
	if errors.Unwrap(err) != nil {
		t.Fatal("unsafe retained cause")
	}
	return typed
}

func TestStreamSuccessAndExactRequests(t *testing.T) {
	h := newHarness(t, standardSteps()...)
	creds, err := h.client.Register(context.Background(), h.options())
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientID != "client-private" || creds.ClientSecret != "secret-private" || creds.Mode != Stream ||
		creds.AgentID != "000123" || creds.RobotCode != "robot-private" || creds.UnifiedAppID != "000456" ||
		creds.DeviceCode != "device-private" {
		t.Fatal("credentials were lost, inferred or coerced")
	}
	wantBodies := []map[string]any{{}, {"nonce": "nonce-private", "mode": "STREAM"}, {"device_code": "device-private"}}
	if !reflect.DeepEqual(h.bodies, wantBodies) {
		t.Fatal("unexpected request fields")
	}
	if !reflect.DeepEqual(h.events, []string{"init", "begin", "wait", "poll"}) {
		t.Fatal("poll did not wait first")
	}
	if len(h.qr) != 1 || h.qr[0].URL != "https://example.test/verify?private-link" ||
		h.qr[0].VerificationURI != "https://example.test/verify" || h.qr[0].UserCode != "user-private" ||
		h.qr[0].ExpiresIn != 120 || h.qr[0].ExpiresAt != h.clock.now().Add(118*time.Second).UnixMilli() {
		t.Fatal("incorrect QR notification")
	}
	if !reflect.DeepEqual(h.states, []State{Success}) {
		t.Fatal("missing success callback")
	}
}

func TestHTTPSAndSource(t *testing.T) {
	steps := standardSteps()
	steps[2].body = strings.TrimSuffix(successJSON, "}") + `,"mode":"HTTPS"}`
	h := newHarness(t, steps...)
	opts := h.options()
	source := ""
	opts.Source, opts.Mode, opts.OutgoingURL = &source, HTTPS, "https://example.test/callback?a=1"
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil || creds.Mode != HTTPS {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.bodies[0], map[string]any{"source": ""}) ||
		!reflect.DeepEqual(h.bodies[1], map[string]any{"nonce": "nonce-private", "mode": "HTTPS", "outgoing_url": opts.OutgoingURL}) {
		t.Fatal("wrong HTTPS/source fields")
	}
}

func TestAllStatesAndTransitions(t *testing.T) {
	sequence := []State{Waiting, Waiting, Scanned, Creating, Selecting, Selecting, Creating, Publishing, Approving, Success}
	steps := standardSteps()[:2]
	for _, state := range sequence {
		body := fmt.Sprintf(`{"errcode":0,"status":%q}`, state)
		if state == Success {
			body = successJSON
		}
		steps = append(steps, step{stage: "poll", body: body, delay: 100 * time.Millisecond})
	}
	h := newHarness(t, steps...)
	_, err := h.client.Register(context.Background(), h.options())
	if err != nil {
		t.Fatal(err)
	}
	want := []State{Waiting, Scanned, Creating, Selecting, Creating, Publishing, Approving, Success}
	if !reflect.DeepEqual(h.states, want) || len(h.waits) != len(sequence) || len(h.qr) != 1 {
		t.Fatal("wrong transition notifications or wait count")
	}
	for i, event := range h.events {
		if event == "poll" && (i == 0 || h.events[i-1] != "wait") {
			t.Fatal("poll requests not serial and interval-separated")
		}
	}
}

func TestTerminalFailures(t *testing.T) {
	for _, tc := range []struct {
		state State
		code  Code
	}{{Fail, RegistrationFailed}, {Expired, SessionExpired}} {
		t.Run(string(tc.state), func(t *testing.T) {
			steps := standardSteps()
			steps[2].body = fmt.Sprintf(`{"errcode":0,"status":%q}`, tc.state)
			h := newHarness(t, steps...)
			creds, err := h.client.Register(context.Background(), h.options())
			assertError(t, err, tc.code, "poll")
			if creds != nil || !reflect.DeepEqual(h.states, []State{tc.state}) || len(h.calls) != 3 {
				t.Fatal("wrong terminal failure behavior")
			}
		})
	}
}

func TestInvalidOptionsMakeNoRequests(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Options)
	}{
		{"missing QR", func(o *Options) { o.OnQRCode = nil }},
		{"negative timeout", func(o *Options) { o.Timeout = -1 }},
		{"bad mode", func(o *Options) { o.Mode = "stream" }},
		{"stream outgoing", func(o *Options) { o.OutgoingURL = "https://example.test" }},
		{"https missing", func(o *Options) { o.Mode = HTTPS }},
	}
	for _, address := range []string{"http://example.test", "https://name:password@example.test", "https://name@example.test", "https:///path", "https://", "https://example.test:99999", "https://example.test:0", "https://example.test:bad", "https://example.test:", "https://[not-ipv6]/", "https://example.test/a b", "https://example.test/\n"} {
		address := address
		cases = append(cases, struct {
			name string
			edit func(*Options)
		}{"URL " + address, func(o *Options) { o.Mode = HTTPS; o.OutgoingURL = address }})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			opts := h.options()
			tc.edit(&opts)
			_, err := h.client.Register(context.Background(), opts)
			assertError(t, err, InvalidOptions, "validate")
		})
	}
	h := newHarness(t)
	_, err := h.client.Register(nil, h.options())
	assertError(t, err, InvalidOptions, "validate")
	for _, cfg := range []Config{{RequestTimeout: -1}, {MaxResponseBytes: -1}, {MaxResponseBytes: math.MaxInt64}} {
		_, err := NewClient(cfg)
		assertError(t, err, InvalidOptions, "validate")
	}
}

func TestPreCancelledAndDeadline(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := h.client.Register(ctx, h.options())
	assertError(t, err, Aborted, "validate")
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = h.client.Register(ctx, h.options())
	assertError(t, err, Timeout, "validate")
}

func TestProtocolValidationAtEveryStage(t *testing.T) {
	type protocolCase struct {
		name, stage, body string
		code              Code
	}
	cases := []protocolCase{}
	for _, stage := range []string{"init", "begin", "poll"} {
		for _, body := range []string{"", "not json private", "[]", "null", "42", "{}", `{"errcode":false}`, `{"errcode":"0"}`, `{"errcode":null}`, `{"errcode":0} {}`, `{"errcode":0} trailing`} {
			cases = append(cases, protocolCase{stage + body, stage, body, ProtocolError})
		}
		for _, body := range []string{`{"errcode":42,"errmsg":"secret-private"}`, `{"errcode":1e-9999}`} {
			cases = append(cases, protocolCase{stage + body, stage, body, APIError})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := standardSteps()
			index := map[string]int{"init": 0, "begin": 1, "poll": 2}[tc.stage]
			steps[index].body = tc.body
			h := newHarness(t, steps[:index+1]...)
			creds, err := h.client.Register(context.Background(), h.options())
			assertError(t, err, tc.code, tc.stage)
			if creds != nil || len(h.states) != 0 || len(h.calls) != index+1 {
				t.Fatal("protocol failure continued or notified success")
			}
		})
	}
}

func mutateJSON(t *testing.T, raw, key string, value any, remove bool) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if remove {
		delete(m, key)
	} else {
		m[key] = value
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRequiredFieldsAndTTLValidation(t *testing.T) {
	for _, tc := range []struct {
		stage, raw string
		keys       []string
	}{
		{"init", initJSON, []string{"nonce", "expires_in"}},
		{"begin", beginJSON, []string{"device_code", "user_code", "verification_uri", "verification_uri_complete", "expires_in", "interval"}},
		{"poll", successJSON, []string{"status", "client_id", "client_secret"}},
	} {
		for _, key := range tc.keys {
			for i, value := range []any{nil, "", "  ", false, 0, -1, 1.5, "120", 1e20} {
				t.Run(fmt.Sprintf("%s/%s/%d", tc.stage, key, i), func(t *testing.T) {
					// A numeric-looking string is valid for opaque string fields.
					if value == "120" && key != "expires_in" && key != "interval" && key != "status" && !strings.HasPrefix(key, "verification_uri") {
						return
					}
					steps := standardSteps()
					index := map[string]int{"init": 0, "begin": 1, "poll": 2}[tc.stage]
					steps[index].body = mutateJSON(t, tc.raw, key, value, i == 0)
					h := newHarness(t, steps[:index+1]...)
					_, err := h.client.Register(context.Background(), h.options())
					assertError(t, err, ProtocolError, tc.stage)
					if len(h.states) != 0 {
						t.Fatal("invalid success notified")
					}
				})
			}
		}
	}
}

func TestInvalidVerificationURIs(t *testing.T) {
	for _, key := range []string{"verification_uri", "verification_uri_complete"} {
		for _, value := range []string{"http://example.test/", "https://u:p@example.test/", "https://example.test:99999/", "https://", "/relative"} {
			steps := standardSteps()
			steps[1].body = mutateJSON(t, beginJSON, key, value, false)
			h := newHarness(t, steps[:2]...)
			_, err := h.client.Register(context.Background(), h.options())
			assertError(t, err, ProtocolError, "begin")
			if len(h.qr) != 0 {
				t.Fatal("invalid QR delivered")
			}
		}
	}
}

func TestSuccessModeAndOptionalIDs(t *testing.T) {
	for _, requested := range []Mode{Stream, HTTPS} {
		for _, value := range []any{nil, "STREAM", "HTTPS", "BAD", false, 7} {
			t.Run(fmt.Sprintf("%s/%v", requested, value), func(t *testing.T) {
				steps := standardSteps()
				steps[2].body = mutateJSON(t, successJSON, "mode", value, value == nil)
				h := newHarness(t, steps...)
				opts := h.options()
				opts.Mode = requested
				if requested == HTTPS {
					opts.OutgoingURL = "https://example.test/callback"
				}
				creds, err := h.client.Register(context.Background(), opts)
				if value == string(requested) || (value == nil && requested == Stream) {
					if err != nil || creds.Mode != requested {
						t.Fatal("valid mode rejected")
					}
				} else {
					assertError(t, err, ProtocolError, "poll")
					if len(h.states) != 0 || creds != nil {
						t.Fatal("invalid mode notified success")
					}
				}
			})
		}
	}
	for _, key := range []string{"agent_id", "robot_code", "unified_app_id"} {
		for _, value := range []any{nil, false, 123, []any{}, map[string]any{}} {
			steps := standardSteps()
			steps[2].body = mutateJSON(t, successJSON, key, value, false)
			h := newHarness(t, steps...)
			_, err := h.client.Register(context.Background(), h.options())
			assertError(t, err, ProtocolError, "poll")
			if len(h.states) != 0 {
				t.Fatal("invalid ID notified success")
			}
		}
	}
	steps := standardSteps()
	steps[2].body = `{"errcode":0,"status":"SUCCESS","client_id":"id","client_secret":"secret","app_id":123}`
	h := newHarness(t, steps...)
	creds, err := h.client.Register(context.Background(), h.options())
	if err != nil || creds.AgentID != "" || creds.RobotCode != "" || creds.UnifiedAppID != "" || creds.RobotName != "" {
		t.Fatal("missing optional IDs inferred")
	}
}

// decodeSettings returns the begin request's settings field parsed as JSON.
// It fails unless settings is a JSON *string*, never a nested object.
func decodeSettings(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	raw, ok := body["settings"].(string)
	if !ok {
		t.Fatalf("begin request lacks a JSON-string settings field: %#v", body)
	}
	var settings map[string]string
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("settings is not a JSON object string: %v", err)
	}
	return settings
}

func TestRobotNameSentAsJSONStringSettings(t *testing.T) {
	h := newHarness(t, standardSteps()...)
	opts := h.options()
	opts.RobotName = " \t灵跃 \n"
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	// init and poll are untouched; begin gains exactly one string field.
	wantBodies := []map[string]any{
		{},
		{"nonce": "nonce-private", "mode": "STREAM", "settings": `{"defaultRobotName":"灵跃"}`},
		{"device_code": "device-private"},
	}
	if !reflect.DeepEqual(h.bodies, wantBodies) {
		t.Fatalf("unexpected request bodies: %#v", h.bodies)
	}
	if settings := decodeSettings(t, h.bodies[1]); !reflect.DeepEqual(settings, map[string]string{"defaultRobotName": "灵跃"}) {
		t.Fatalf("settings must carry exactly the trimmed name: %#v", settings)
	}
	// The pre-filled name is not the effective name; none was returned here.
	if creds.RobotName != "" {
		t.Fatal("pre-filled name was inferred as the effective robot name")
	}
}

func TestRobotNameRoundTripsSpecialCharacters(t *testing.T) {
	cases := []struct{ name, value string }{
		{"quotes and backslashes", `he said "hi" \ C:\path \\`},
		{"newlines and tabs", "line1\nline2\r\ttab"},
		{"emoji", "😀🎉 机器人"},
		{"html", `<b>&</b> 'single' &amp;`},
		{"json lookalike", `{"defaultRobotName":"x","welcome_message":"y"}`},
		{"control and separators", "\x00\x1f\u0085\u2028\u2029\x7f"},
		{"bom combining and ideographic space", "\ufeff\u3000e\u0301"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			opts.RobotName = "  " + tc.value + "  "
			if _, err := h.client.Register(context.Background(), opts); err != nil {
				t.Fatal(err)
			}
			// Compare after JSON decoding: encoding/json escapes <, > and & as
			// \u003c etc., so the wire bytes legitimately differ from the name.
			if settings := decodeSettings(t, h.bodies[1]); !reflect.DeepEqual(settings, map[string]string{"defaultRobotName": tc.value}) {
				t.Fatalf("name did not round-trip: %#v", settings)
			}
		})
	}
}

func TestRobotNameUTF16LengthLimit(t *testing.T) {
	const emoji = "😀" // one rune, four UTF-8 bytes, two UTF-16 code units
	cases := []struct {
		name  string
		value string
		ok    bool
	}{
		{"64 ascii", strings.Repeat("a", 64), true},
		{"65 ascii", strings.Repeat("a", 65), false},
		{"32 emoji = 64 units", strings.Repeat(emoji, 32), true},
		{"33 emoji = 66 units", strings.Repeat(emoji, 33), false},
		{"63 ascii + emoji = 65 units", strings.Repeat("a", 63) + emoji, false},
		{"62 ascii + emoji = 64 units", strings.Repeat("a", 62) + emoji, true},
		{"32 emoji + ascii = 65 units", strings.Repeat(emoji, 32) + "a", false},
		{"padded 64 is trimmed first", " " + strings.Repeat("a", 64) + " ", true},
		{"padded 65 is trimmed first", " " + strings.Repeat("a", 65) + " ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			opts.RobotName = tc.value
			creds, err := h.client.Register(context.Background(), opts)
			if !tc.ok {
				assertError(t, err, InvalidOptions, "validate")
				if creds != nil || len(h.calls) != 0 {
					t.Fatal("over-long name reached the network")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := decodeSettings(t, h.bodies[1])["defaultRobotName"]; got != strings.TrimSpace(tc.value) {
				t.Fatal("accepted name was altered")
			}
		})
	}
	// A rejected name never reaches the network and is never echoed.
	h := newHarness(t)
	opts := h.options()
	opts.RobotName = strings.Repeat("name-private", 6)
	_, err := h.client.Register(context.Background(), opts)
	assertError(t, err, InvalidOptions, "validate")
	assertNoSensitiveError(t, err, "name-private")
	if len(h.calls) != 0 {
		t.Fatal("over-long name reached the network")
	}
}

func TestBlankRobotNameIsNotSent(t *testing.T) {
	// The last entry consists of Unicode spaces that strings.TrimSpace removes.
	for _, name := range []string{"", "   ", "\t\n\r ", "\u3000\u0085\u2028"} {
		h := newHarness(t, standardSteps()...)
		opts := h.options()
		opts.RobotName = name
		if _, err := h.client.Register(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		if _, sent := h.bodies[1]["settings"]; sent {
			t.Fatalf("blank name %q produced a settings field", name)
		}
		if !reflect.DeepEqual(h.bodies[1], map[string]any{"nonce": "nonce-private", "mode": "STREAM"}) {
			t.Fatal("begin request changed for a blank name")
		}
	}
}

func TestSuccessRobotName(t *testing.T) {
	cases := []struct {
		name   string
		value  any
		remove bool
		want   string
		fails  bool
	}{
		{"absent", nil, true, "", false},
		{"null", nil, false, "", false},
		{"empty", "", false, "", false},
		{"blank", " \t\n\r\u3000", false, "", false},
		{"name", "灵跃", false, "灵跃", false},
		{"not trimmed", "  灵跃  ", false, "  灵跃  ", false},
		{"numeric-looking string", "000123", false, "000123", false},
		{"emoji", "😀机器人", false, "😀机器人", false},
		{"number", 7, false, "", true},
		{"float", 1.5, false, "", true},
		{"boolean", false, false, "", true},
		{"object", map[string]any{}, false, "", true},
		{"array", []any{}, false, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := standardSteps()
			steps[2].body = mutateJSON(t, successJSON, "robot_name", tc.value, tc.remove)
			h := newHarness(t, steps...)
			creds, err := h.client.Register(context.Background(), h.options())
			if tc.fails {
				assertError(t, err, ProtocolError, "poll")
				if creds != nil || len(h.states) != 0 {
					t.Fatal("invalid robot_name notified success")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if creds.RobotName != tc.want || !reflect.DeepEqual(h.states, []State{Success}) {
				t.Fatalf("RobotName=%q, want %q; states=%v", creds.RobotName, tc.want, h.states)
			}
		})
	}
	// Only the server-returned name counts; the pre-filled one is never copied.
	for _, tc := range []struct{ prefilled, returned, want string }{
		{"预填", "生效", "生效"}, {"预填", "", ""}, {"预填", "  ", ""}, {"", "生效", "生效"},
	} {
		steps := standardSteps()
		steps[2].body = mutateJSON(t, successJSON, "robot_name", tc.returned, false)
		h := newHarness(t, steps...)
		opts := h.options()
		opts.RobotName = tc.prefilled
		creds, err := h.client.Register(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if creds.RobotName != tc.want {
			t.Fatalf("prefilled %q, returned %q: got %q, want %q", tc.prefilled, tc.returned, creds.RobotName, tc.want)
		}
	}
}

func TestSuccessUserAndCorpIDs(t *testing.T) {
	for _, key := range []string{"user_id", "corp_id"} {
		t.Run(key, func(t *testing.T) {
			cases := []struct {
				name   string
				value  any
				remove bool
				want   string
				fails  bool
			}{
				{"absent", nil, true, "", false},
				{"null", nil, false, "", false},
				{"empty", "", false, "", false},
				{"blank", " \t\n\r　", false, "", false},
				{"value", "000123", false, "000123", false},
				{"not trimmed", "  identity  ", false, "  identity  ", false},
				{"number", 7, false, "", true},
				{"float", 1.5, false, "", true},
				{"boolean", false, false, "", true},
				{"object", map[string]any{}, false, "", true},
				{"array", []any{}, false, "", true},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					steps := standardSteps()
					steps[2].body = mutateJSON(t, successJSON, key, tc.value, tc.remove)
					h := newHarness(t, steps...)
					creds, err := h.client.Register(context.Background(), h.options())
					if tc.fails {
						assertError(t, err, ProtocolError, "poll")
						if creds != nil || len(h.states) != 0 {
							t.Fatal("invalid operator identity notified success")
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					got := creds.UserID
					other := creds.CorpID
					if key == "corp_id" {
						got, other = other, got
					}
					if got != tc.want || other != "" || !reflect.DeepEqual(h.states, []State{Success}) {
						t.Fatalf("identity=%q, other=%q; want %q and empty", got, other, tc.want)
					}
				})
			}
		})
	}

	steps := standardSteps()
	steps[2].body = strings.TrimSuffix(successJSON, "}") + `,"user_id":"staff-000123","corp_id":"corp-000456"}`
	h := newHarness(t, steps...)
	opts := h.options()
	opts.RobotName = "staff-000123" // Never a source for either identity field.
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil || creds.UserID != "staff-000123" || creds.CorpID != "corp-000456" {
		t.Fatalf("operator identity lost or inferred: %#v, %v", creds, err)
	}
}

func TestOperatorIdentityIgnoredOutsideSuccess(t *testing.T) {
	const stray = `"user_id":"stray-staff-private","corp_id":"stray-corp-private","client_id":"id-private","client_secret":"secret-private"`
	steps := standardSteps()
	steps[2].body = fmt.Sprintf(`{"errcode":0,"status":"WAITING",%s}`, stray)
	steps = append(steps, step{stage: "poll", body: successJSON})
	h := newHarness(t, steps...)
	creds, err := h.client.Register(context.Background(), h.options())
	if err != nil || creds.UserID != "" || creds.CorpID != "" {
		t.Fatal("identity from an intermediate poll surfaced or was inferred")
	}
	for _, tc := range []struct {
		state State
		code  Code
	}{{Fail, RegistrationFailed}, {Expired, SessionExpired}, {"UNKNOWN", ProtocolError}} {
		steps := standardSteps()
		steps[2].body = fmt.Sprintf(`{"errcode":0,"status":%q,%s}`, tc.state, stray)
		h := newHarness(t, steps...)
		creds, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, tc.code, "poll")
		assertNoSensitiveError(t, err, "stray-staff-private", "stray-corp-private", "id-private")
		if creds != nil || len(h.calls) != 3 {
			t.Fatal("terminal response with identity returned credentials or kept polling")
		}
	}
}

func TestFetchRobotNameDiscardsOperatorIdentity(t *testing.T) {
	body := strings.TrimSuffix(renamedJSON, "}") + `,"user_id":"staff-private","corp_id":"corp-private"}`
	h := newHarness(t, step{stage: "poll", body: body})
	name, err := h.client.FetchRobotName(context.Background(), "device-private")
	if err != nil || name != "灵跃（已改名）" {
		t.Fatalf("got %q, %v", name, err)
	}
	for _, identity := range []string{"staff-private", "corp-private"} {
		if strings.Contains(name, identity) {
			t.Fatal("FetchRobotName exposed operator identity")
		}
	}
	if !reflect.DeepEqual(h.calls, []string{"poll"}) || len(h.waits) != 0 {
		t.Fatal("FetchRobotName did not remain a single read-only poll")
	}
}

func TestRobotNameIgnoredOutsideSuccess(t *testing.T) {
	// Intermediate and terminal responses that smuggle robot_name (and even
	// credentials) must neither surface them nor disturb the normal flow.
	const stray = `"robot_name":"stray-private","client_id":"id-private","client_secret":"secret-private"`
	sequence := []State{Waiting, Scanned, Creating, Success}
	steps := standardSteps()[:2]
	for _, state := range sequence {
		body := fmt.Sprintf(`{"errcode":0,"status":%q,%s}`, state, stray)
		if state == Success {
			body = successJSON // no robot_name: nothing earlier may be inferred
		}
		steps = append(steps, step{stage: "poll", body: body})
	}
	h := newHarness(t, steps...)
	opts := h.options()
	opts.RobotName = "prefill-private"
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if creds.RobotName != "" {
		t.Fatal("robot_name from a non-SUCCESS poll surfaced in the result")
	}
	if !reflect.DeepEqual(h.states, []State{Waiting, Scanned, Creating, Success}) || len(h.calls) != 2+len(sequence) {
		t.Fatal("polling did not continue normally through intermediate states")
	}
	for _, tc := range []struct {
		state State
		code  Code
	}{{Fail, RegistrationFailed}, {Expired, SessionExpired}, {"UNKNOWN", ProtocolError}} {
		steps := standardSteps()
		steps[2].body = fmt.Sprintf(`{"errcode":0,"status":%q,%s}`, tc.state, stray)
		h := newHarness(t, steps...)
		creds, err := h.client.Register(context.Background(), h.options())
		assertError(t, err, tc.code, "poll")
		assertNoSensitiveError(t, err, "stray-private", "id-private")
		if creds != nil || len(h.calls) != 3 {
			t.Fatal("terminal response with robot_name returned credentials or kept polling")
		}
	}
}

// welcomeMessageOf returns the begin request's top-level welcome_message. It
// fails unless the field is present and is a JSON string.
func welcomeMessageOf(t *testing.T, body map[string]any) string {
	t.Helper()
	value, ok := body["welcome_message"].(string)
	if !ok {
		t.Fatalf("begin request lacks a JSON-string welcome_message field: %#v", body)
	}
	return value
}

func TestWelcomeMessageSentAsTopLevelBeginField(t *testing.T) {
	for _, mode := range []Mode{Stream, HTTPS} {
		steps := standardSteps()
		if mode == HTTPS {
			// A HTTPS session must be answered with its mode.
			steps[2].body = strings.TrimSuffix(successJSON, "}") + `,"mode":"HTTPS"}`
		}
		h := newHarness(t, steps...)
		opts := h.options()
		opts.RobotName, opts.WelcomeMessage, opts.Mode = "灵跃", "  你好，欢迎使用\n", mode
		if mode == HTTPS {
			opts.OutgoingURL = "https://example.test/callback"
		}
		if _, err := h.client.Register(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		// init and poll are untouched; begin gains exactly one top-level
		// string field next to the untouched settings field.
		wantBegin := map[string]any{
			"nonce": "nonce-private", "mode": string(mode), "settings": `{"defaultRobotName":"灵跃"}`,
			"welcome_message": "你好，欢迎使用",
		}
		if mode == HTTPS {
			wantBegin["outgoing_url"] = opts.OutgoingURL
		}
		wantBodies := []map[string]any{{}, wantBegin, {"device_code": "device-private"}}
		if !reflect.DeepEqual(h.bodies, wantBodies) {
			t.Fatalf("unexpected request bodies: %#v", h.bodies)
		}
		if settings := decodeSettings(t, h.bodies[1]); !reflect.DeepEqual(settings, map[string]string{"defaultRobotName": "灵跃"}) {
			t.Fatalf("welcome_message leaked into settings: %#v", settings)
		}
	}
}

func TestWelcomeMessageAndRobotNameAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		name, robotName, welcome string
		want                     map[string]any
	}{
		{"welcome only", "", "你好", map[string]any{"nonce": "nonce-private", "mode": "STREAM", "welcome_message": "你好"}},
		{"robot name only", "灵跃", "", map[string]any{"nonce": "nonce-private", "mode": "STREAM", "settings": `{"defaultRobotName":"灵跃"}`}},
		{"both", "灵跃", "你好", map[string]any{"nonce": "nonce-private", "mode": "STREAM", "settings": `{"defaultRobotName":"灵跃"}`, "welcome_message": "你好"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			opts.RobotName, opts.WelcomeMessage = tc.robotName, tc.welcome
			if _, err := h.client.Register(context.Background(), opts); err != nil {
				t.Fatal(err)
			}
			// DeepEqual also proves the absent field is really absent.
			if !reflect.DeepEqual(h.bodies[1], tc.want) {
				t.Fatalf("begin body: %#v", h.bodies[1])
			}
		})
	}
}

func TestWelcomeMessageRoundTripsSpecialCharacters(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"quotes and backslashes", `he said "hi" \ C:\path \\`},
		{"newlines and tabs", "line1\nline2\r\ttab"},
		{"emoji", "😀🎉 你好"},
		{"html", `<b>&</b> 'single' &amp;`},
		{"json lookalike", `{"defaultRobotName":"x","settings":"y"}`},
		{"control and separators", "\x00\x1f\u0085\u2028\u2029\x7f"},
		{"bom combining and ideographic space", "\ufeff\u3000e\u0301"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			opts.WelcomeMessage = "  " + tc.value + "  "
			if _, err := h.client.Register(context.Background(), opts); err != nil {
				t.Fatal(err)
			}
			// Compared after JSON decoding: encoding/json escapes <, > and &
			// on the wire, so the bytes legitimately differ from the message.
			if got := welcomeMessageOf(t, h.bodies[1]); got != tc.value {
				t.Fatalf("message did not round-trip: %q", got)
			}
			if _, sent := h.bodies[1]["settings"]; sent {
				t.Fatal("welcome_message unexpectedly produced a settings field")
			}
		})
	}
}

func TestWelcomeMessageRuneCountLimit(t *testing.T) {
	const emoji = "😀" // one code point, four UTF-8 bytes, two UTF-16 code units
	cases := []struct {
		name  string
		value string
		ok    bool
	}{
		{"499 ascii", strings.Repeat("a", 499), true},
		{"500 ascii", strings.Repeat("a", 500), false},
		{"499 emoji = 998 UTF-16 units", strings.Repeat(emoji, 499), true},
		{"500 emoji = 1000 UTF-16 units", strings.Repeat(emoji, 500), false},
		{"498 ascii + emoji = 499 code points, 500 units", strings.Repeat("a", 498) + emoji, true},
		{"499 ascii + emoji = 500 code points", strings.Repeat("a", 499) + emoji, false},
		{"249 ascii + 250 emoji = 499 code points, 749 units", strings.Repeat("a", 249) + strings.Repeat(emoji, 250), true},
		{"padded 499 is trimmed first", " " + strings.Repeat("a", 499) + " ", true},
		{"padded 500 is trimmed first", " " + strings.Repeat("a", 500) + " ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			opts.WelcomeMessage = tc.value
			creds, err := h.client.Register(context.Background(), opts)
			if !tc.ok {
				assertError(t, err, InvalidOptions, "validate")
				if creds != nil || len(h.calls) != 0 {
					t.Fatal("over-long message reached the network")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := welcomeMessageOf(t, h.bodies[1]); got != strings.TrimSpace(tc.value) {
				t.Fatal("accepted message was altered")
			}
		})
	}
	// A rejected message never reaches the network and is never echoed.
	h := newHarness(t)
	opts := h.options()
	opts.WelcomeMessage = strings.Repeat("welcome-private ", 32)
	_, err := h.client.Register(context.Background(), opts)
	assertError(t, err, InvalidOptions, "validate")
	assertNoSensitiveError(t, err, "welcome-private")
	if len(h.calls) != 0 {
		t.Fatal("over-long message reached the network")
	}
}

func TestBlankWelcomeMessageIsNotSent(t *testing.T) {
	// The last entry consists of Unicode spaces that strings.TrimSpace removes.
	for _, message := range []string{"", "   ", "\t\n\r ", "\u3000\u0085\u2028"} {
		h := newHarness(t, standardSteps()...)
		opts := h.options()
		opts.WelcomeMessage = message
		if _, err := h.client.Register(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		if _, sent := h.bodies[1]["welcome_message"]; sent {
			t.Fatalf("blank message %q produced a welcome_message field", message)
		}
		if !reflect.DeepEqual(h.bodies[1], map[string]any{"nonce": "nonce-private", "mode": "STREAM"}) {
			t.Fatal("begin request changed for a blank message")
		}
	}
}

func TestWelcomeMessageBeginAPIErrorIsNotRetried(t *testing.T) {
	steps := standardSteps()
	steps[1].body = `{"errcode":400787,"errmsg":"welcome-private"}`
	h := newHarness(t, steps...)
	opts := h.options()
	opts.WelcomeMessage = "welcome-private"
	creds, err := h.client.Register(context.Background(), opts)
	typed := assertError(t, err, APIError, "begin")
	if typed.ServerCode == nil || *typed.ServerCode != 400787 {
		t.Fatal("safe server code not preserved")
	}
	if creds != nil || !reflect.DeepEqual(h.calls, []string{"init", "begin"}) || len(h.qr) != 0 || len(h.waits) != 0 {
		t.Fatal("begin API error was retried or continued")
	}
	assertNoSensitiveError(t, err, "welcome-private")
}

// renamedJSON is a SUCCESS poll for a finished session whose robot was renamed
// meanwhile. Like the real server it repeats the credentials, which must not
// surface through FetchRobotName.
const renamedJSON = `{"errcode":0,"status":"SUCCESS","robot_name":"灵跃（已改名）","client_id":"client-private","client_secret":"secret-private","agent_id":"agent-private","robot_code":"robot-private","unified_app_id":"app-private","mode":"HTTPS"}`

func TestFetchRobotNameSingleSuccessPoll(t *testing.T) {
	for _, deviceCode := range []string{"device-private", `dev"ice\`, " \u3000device-private\u3000 "} {
		h := newHarness(t, step{stage: "poll", body: renamedJSON})
		name, err := h.client.FetchRobotName(context.Background(), deviceCode)
		if err != nil || name != "灵跃（已改名）" {
			t.Fatalf("got %q, %v", name, err)
		}
		// Exactly one poll carrying exactly device_code, verbatim: no init,
		// begin, wait, retry, callback or credential.
		if !reflect.DeepEqual(h.calls, []string{"poll"}) ||
			!reflect.DeepEqual(h.bodies, []map[string]any{{"device_code": deviceCode}}) {
			t.Fatalf("unexpected requests: %v %q", h.calls, h.bodies)
		}
		if len(h.waits) != 0 || len(h.states) != 0 || len(h.qr) != 0 {
			t.Fatal("FetchRobotName waited or notified")
		}
		for _, secret := range []string{"client-private", "secret-private", "agent-private", "robot-private", "app-private", "device-private"} {
			if strings.Contains(name, secret) {
				t.Fatal("credential leaked into the returned name")
			}
		}
	}
}

func TestFetchRobotNameNameVariants(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  any
		remove bool
		want   string
		fails  bool
	}{
		{"absent", nil, true, "", false},
		{"null", nil, false, "", false},
		{"empty", "", false, "", false},
		{"blank", " \t\n\r\u3000", false, "", false},
		{"name", "灵跃", false, "灵跃", false},
		{"not trimmed", "  灵跃  ", false, "  灵跃  ", false},
		{"numeric-looking string", "000123", false, "000123", false},
		{"emoji", "😀机器人", false, "😀机器人", false},
		{"number", 7, false, "", true},
		{"float", 1.5, false, "", true},
		{"boolean", false, false, "", true},
		{"object", map[string]any{}, false, "", true},
		{"array", []any{}, false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, step{stage: "poll", body: mutateJSON(t, renamedJSON, "robot_name", tc.value, tc.remove)})
			name, err := h.client.FetchRobotName(context.Background(), "device-private")
			if tc.fails {
				assertError(t, err, ProtocolError, "poll")
				if name != "" {
					t.Fatal("invalid robot_name returned a name")
				}
			} else if err != nil || name != tc.want {
				t.Fatalf("got %q, %v; want %q", name, err, tc.want)
			}
			if !reflect.DeepEqual(h.calls, []string{"poll"}) {
				t.Fatal("FetchRobotName was retried")
			}
		})
	}
}

func TestFetchRobotNameNonSuccessStatuses(t *testing.T) {
	// Only FAIL and EXPIRED (the latter is what an expired device code
	// reports) have a meaning; intermediate and unknown statuses do not name
	// anything. Stray fields must not surface either way.
	const stray = `"robot_name":"stray-private","user_id":"stray-staff-private","corp_id":"stray-corp-private","client_id":"id-private","client_secret":"secret-private","fail_reason":"fail_reason"`
	for _, status := range []string{"FAIL", "EXPIRED", "WAITING", "SCANNED", "CREATING", "SELECTING", "PUBLISHING", "APPROVING", "UNKNOWN", "success", "  ", ""} {
		want := ProtocolError
		if status == "FAIL" || status == "EXPIRED" {
			want = SessionExpired
		}
		t.Run(fmt.Sprintf("%q", status), func(t *testing.T) {
			h := newHarness(t, step{stage: "poll", body: fmt.Sprintf(`{"errcode":0,"status":%q,%s}`, status, stray)})
			name, err := h.client.FetchRobotName(context.Background(), "device-private")
			assertError(t, err, want, "poll")
			if name != "" || !reflect.DeepEqual(h.calls, []string{"poll"}) || len(h.waits) != 0 {
				t.Fatal("non-SUCCESS status returned a name or kept polling")
			}
			assertNoSensitiveError(t, err, "stray-private", "stray-staff-private", "stray-corp-private", "id-private")
		})
	}
	for _, body := range []string{`{"errcode":0}`, `{"errcode":0,"status":null}`, `{"errcode":0,"status":7}`, `{"errcode":0,"status":true}`, `{"errcode":0,"status":[]}`} {
		h := newHarness(t, step{stage: "poll", body: body})
		_, err := h.client.FetchRobotName(context.Background(), "device-private")
		assertError(t, err, ProtocolError, "poll")
		if !reflect.DeepEqual(h.calls, []string{"poll"}) {
			t.Fatal("missing or malformed status was retried")
		}
	}
}

func TestFetchRobotNameRejectsBlankDeviceCodeAndContext(t *testing.T) {
	for _, deviceCode := range []string{"", "   ", "\t\n\r ", "\u3000\u0085\u2028"} {
		h := newHarness(t)
		name, err := h.client.FetchRobotName(context.Background(), deviceCode)
		assertError(t, err, InvalidOptions, "validate")
		if name != "" || len(h.calls) != 0 {
			t.Fatal("blank device code reached the network")
		}
	}
	h := newHarness(t)
	if _, err := h.client.FetchRobotName(nil, "device-private"); !errors.As(err, new(*Error)) {
		t.Fatal("nil context accepted")
	} else {
		assertError(t, err, InvalidOptions, "validate")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	name, err := h.client.FetchRobotName(ctx, "device-private")
	assertError(t, err, Aborted, "validate")
	if name != "" || len(h.calls) != 0 {
		t.Fatal("cancelled context reached the network")
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = h.client.FetchRobotName(ctx, "device-private")
	assertError(t, err, Timeout, "validate")
	// Options are validated before the context, like Register.
	_, err = h.client.FetchRobotName(ctx, "")
	assertError(t, err, InvalidOptions, "validate")
	if len(h.calls) != 0 {
		t.Fatal("expired context reached the network")
	}
}
