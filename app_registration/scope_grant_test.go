package registration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildScopeGrantLinkExactEncoding(t *testing.T) {
	for _, tc := range []struct {
		name     string
		clientID string
		source   string
	}{
		{"Chinese", "企业应用", "中文来源"},
		{"ampersand", "id&next=value", "one&two=three"},
		{"spaces", "id with space", "source with space"},
		{"emoji", "id-😀", "source-🎉"},
		{"hash", "id#fragment", "source#fragment"},
		{"question", "id?query", "source?query"},
		{"equals", "id=value", "source=value"},
		{"combined", "  中文 & 空格 😀#?==  ", "中文 & 空格 😀#?=="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := tc.source
			got, err := BuildScopeGrantLink(tc.clientID, &source)
			if err != nil {
				t.Fatal(err)
			}
			query := url.Values{}
			query.Set("clientId", strings.TrimSpace(tc.clientID))
			query.Set("source", tc.source)
			want := scopeGrantPage + "?" + query.Encode()
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
			parsed, err := url.Parse(got)
			if err != nil || parsed.Scheme != "https" || parsed.Host != "open-dev.dingtalk.com" || parsed.Path != "/page/scope" || parsed.Fragment != "" {
				t.Fatalf("unexpected link structure: %q", got)
			}
			values, err := url.ParseQuery(parsed.RawQuery)
			if err != nil || len(values) != 2 || values.Get("clientId") != strings.TrimSpace(tc.clientID) || values.Get("source") != tc.source {
				t.Fatalf("query did not round-trip: %#v, %v", values, err)
			}
			if strings.Contains(got, "scope") && strings.Contains(parsed.RawQuery, "scope") {
				t.Fatal("scope list unexpectedly included in query")
			}
		})
	}
}

func TestBuildScopeGrantLinkSourcePresence(t *testing.T) {
	got, err := BuildScopeGrantLink("  client-id  ", nil)
	if err != nil || got != scopeGrantPage+"?clientId=client-id" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, source := range []string{"", "   ", "  retained source  "} {
		got, err := BuildScopeGrantLink("client-id", &source)
		if err != nil {
			t.Fatal(err)
		}
		wantQuery := url.Values{"clientId": []string{"client-id"}, "source": []string{source}}
		if want := scopeGrantPage + "?" + wantQuery.Encode(); got != want {
			t.Fatalf("source %q: got %q, want %q", source, got, want)
		}
	}
}

func TestBuildScopeGrantLinkRejectsBlankWithoutNetwork(t *testing.T) {
	h := newHarness(t)
	for _, clientID := range []string{"", "   ", "\t\n\r ", "　\u0085 "} {
		for _, source := range []*string{nil, stringPointer("source-private")} {
			link, err := BuildScopeGrantLink(clientID, source)
			assertError(t, err, InvalidOptions, "validate")
			if link != "" {
				t.Fatal("invalid client ID produced a link")
			}
			assertNoSensitiveError(t, err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatal("pure link builder reached the network")
	}
}

func TestRegisterScopeGrantReadyAfterSuccess(t *testing.T) {
	h := newHarness(t,
		step{stage: "init", body: initJSON},
		step{stage: "begin", body: beginJSON},
		step{stage: "poll", body: `{"errcode":0,"status":"WAITING"}`},
		step{stage: "poll", body: successJSON},
	)
	opts := h.options()
	source := "  中文 & 😀#?=  "
	opts.Source = &source
	order := []string{}
	opts.OnState = func(state State) error {
		order = append(order, "state:"+string(state))
		if state == Success {
			h.clock.advance(time.Second)
		}
		return nil
	}
	var infos []ScopeGrantInfo
	opts.OnScopeGrantReady = func(info ScopeGrantInfo) error {
		order = append(order, "scope")
		if len(h.states) != 0 {
			t.Fatal("unexpected harness state recorder replacement")
		}
		infos = append(infos, info)
		return nil
	}
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	wantURL, err := BuildScopeGrantLink(creds.ClientID, &source)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].ClientID != creds.ClientID || infos[0].Source != &source || infos[0].URL != wantURL {
		t.Fatalf("wrong scope grant info: %#v", infos)
	}
	if fmt.Sprint(order) != "[state:WAITING state:SUCCESS scope]" {
		t.Fatalf("scope callback was not exactly once after SUCCESS state: %v", order)
	}
	if !strings.Contains(wantURL, "clientId=client-private") {
		t.Fatal("callback did not use the returned client ID")
	}
	if strings.Contains(fmt.Sprintf("%#v", infos[0]), "secret-private") || strings.Contains(fmt.Sprintf("%#v", infos[0]), "device-private") {
		t.Fatal("scope grant info contains secret or device code")
	}
}

func TestRegisterScopeGrantReadySkippedForBlankSource(t *testing.T) {
	for _, source := range []string{"", "   ", "\t\n\r ", "　\u0085 "} {
		h := newHarness(t, standardSteps()...)
		opts := h.options()
		opts.Source = &source
		calls := 0
		opts.OnScopeGrantReady = func(ScopeGrantInfo) error {
			calls++
			return nil
		}
		creds, err := h.client.Register(context.Background(), opts)
		if err != nil || creds == nil {
			t.Fatalf("blank source changed registration: %v", err)
		}
		if calls != 0 {
			t.Fatalf("blank source %q triggered scope callback", source)
		}
		if !reflect.DeepEqual(h.bodies[0], map[string]any{"source": source}) || !reflect.DeepEqual(h.states, []State{Success}) {
			t.Fatal("blank source no longer follows the original registration behavior")
		}
	}
}

func TestRegisterScopeGrantReadyFailureAndDefaultBehavior(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panic=%v", panics), func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			source := "source-private"
			opts.Source = &source
			calls := 0
			opts.OnScopeGrantReady = func(ScopeGrantInfo) error {
				calls++
				if panics {
					panic("secret-private")
				}
				return errors.New("device-private secret-private")
			}
			creds, err := h.client.Register(context.Background(), opts)
			assertError(t, err, CallbackError, "callback")
			assertNoSensitiveError(t, err)
			if creds != nil || calls != 1 || !reflect.DeepEqual(h.states, []State{Success}) {
				t.Fatal("unsafe scope callback result or invocation count")
			}
		})
	}

	// With no scope callback, all existing request and callback behavior stays
	// unchanged even when a non-blank source was supplied.
	h := newHarness(t, standardSteps()...)
	opts := h.options()
	source := "source"
	opts.Source = &source
	creds, err := h.client.Register(context.Background(), opts)
	if err != nil || creds == nil || !reflect.DeepEqual(h.events, []string{"init", "begin", "wait", "poll"}) {
		t.Fatal("nil scope callback changed registration behavior")
	}
}

func TestRegisterScopeGrantReadySuccessCallbackGate(t *testing.T) {
	h := newHarness(t, standardSteps()...)
	opts := h.options()
	source := "source"
	opts.Source = &source
	opts.OnState = func(State) error { return errors.New("state-private") }
	scopeCalls := 0
	opts.OnScopeGrantReady = func(ScopeGrantInfo) error {
		scopeCalls++
		return nil
	}
	creds, err := h.client.Register(context.Background(), opts)
	assertError(t, err, CallbackError, "callback")
	if creds != nil || scopeCalls != 0 {
		t.Fatal("scope callback ran before a successful SUCCESS state callback")
	}

	steps := standardSteps()
	steps[2].body = mutateJSON(t, successJSON, "client_secret", "", false)
	h = newHarness(t, steps...)
	opts = h.options()
	opts.Source = &source
	opts.OnScopeGrantReady = func(ScopeGrantInfo) error {
		scopeCalls++
		return nil
	}
	creds, err = h.client.Register(context.Background(), opts)
	assertError(t, err, ProtocolError, "poll")
	if creds != nil || scopeCalls != 0 || len(h.states) != 0 {
		t.Fatal("incomplete SUCCESS result triggered scope callback")
	}
}

func TestRegisterScopeGrantReadyChecksCancellationAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cancel   bool
		advance  time.Duration
		wantCode Code
	}{
		{"cancellation", true, 0, Aborted},
		{"budget", false, 121 * time.Second, Timeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, standardSteps()...)
			opts := h.options()
			source := "source"
			opts.Source = &source
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opts.OnScopeGrantReady = func(ScopeGrantInfo) error {
				if tc.cancel {
					cancel()
				} else {
					h.clock.advance(tc.advance)
				}
				return nil
			}
			creds, err := h.client.Register(ctx, opts)
			assertError(t, err, tc.wantCode, "callback")
			if creds != nil || !reflect.DeepEqual(h.states, []State{Success}) || len(h.calls) != 3 {
				t.Fatal("scope callback ignored cancellation, budget or request count")
			}
		})
	}
}

func stringPointer(value string) *string { return &value }
