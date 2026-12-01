package registration

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const baseURL = "https://oapi.dingtalk.com"
const scopeGrantPage = "https://open-dev.dingtalk.com/page/scope"
const defaultTimeout = 2 * time.Hour

// BuildScopeGrantLink builds the guidance link for an existing internal
// application. It performs no I/O, opens no page and grants no permissions.
// The platform page computes missing scopes itself; no scope list is accepted.
func BuildScopeGrantLink(clientID string, source *string) (string, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return "", failure(InvalidOptions, "validate")
	}
	query := url.Values{"clientId": []string{clientID}}
	if source != nil {
		// An explicitly provided source, including an empty string, is retained.
		query.Set("source", *source)
	}
	return scopeGrantPage + "?" + query.Encode(), nil
}

// Client owns a redirect-disabled HTTP client and has no per-session state.
// Construct it with NewClient; concurrent Register calls are independent.
type Client struct {
	http           *http.Client
	now            func() time.Time
	wait           func(context.Context, time.Duration) error
	requestTimeout time.Duration
	maxBody        int64
}

// NewClient performs no I/O. Production endpoints cannot be overridden; tests
// inject a RoundTripper instead. Negative limits are invalid.
func NewClient(cfg Config) (*Client, error) {
	if cfg.RequestTimeout < 0 || cfg.MaxResponseBytes < 0 || cfg.MaxResponseBytes == math.MaxInt64 {
		return nil, failure(InvalidOptions, "validate")
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 15 * time.Second
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = 1 << 20
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait == nil {
		cfg.Wait = waitContext
	}
	if cfg.Transport == nil {
		cfg.Transport = &http.Transport{
			Proxy:       http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			// HTTP/2 can transparently retry streams even without GetBody.
			// Keep the conservative default on HTTP/1.1, with no replay body.
			TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{},
			MaxIdleConns:    10,
			IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	return &Client{
		http: &http.Client{Transport: cfg.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		now: cfg.Now, wait: cfg.Wait, requestTimeout: cfg.RequestTimeout, maxBody: cfg.MaxResponseBytes,
	}, nil
}

// CloseIdleConnections releases idle HTTP connections; it does not cancel
// active registrations. Use their contexts for cancellation.
func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func failure(code Code, stage string) *Error { return &Error{Code: code, Stage: stage} }

func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func validHTTPS(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if strings.ContainsAny(s, "\r\n\t ") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.HasPrefix(u.Host, "[") && net.ParseIP(strings.Split(u.Hostname(), "%")[0]) == nil {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func (c *Client) check(ctx context.Context, end time.Time, stage string) error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return failure(Timeout, stage)
		}
		return failure(Aborted, stage)
	}
	if !c.now().Before(end) {
		return failure(Timeout, stage)
	}
	return nil
}

// remaining includes both the injected clock's budget and the caller deadline.
func (c *Client) remaining(ctx context.Context, end time.Time) time.Duration {
	d := end.Sub(c.now())
	if deadline, ok := ctx.Deadline(); ok {
		if parent := time.Until(deadline); parent < d {
			d = parent
		}
	}
	return d
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Register completes one session. No request is ever automatically retried.
// Local failure/cancellation does not revoke anything already created remotely.
func (c *Client) Register(ctx context.Context, opts Options) (*Credentials, error) {
	if ctx == nil || opts.OnQRCode == nil || opts.Timeout < 0 {
		return nil, failure(InvalidOptions, "validate")
	}
	if opts.Mode == "" {
		opts.Mode = Stream
	}
	if (opts.Mode != Stream && opts.Mode != HTTPS) ||
		(opts.Mode == Stream && opts.OutgoingURL != "") ||
		(opts.Mode == HTTPS && !validHTTPS(opts.OutgoingURL)) {
		return nil, failure(InvalidOptions, "validate")
	}
	// RobotName only pre-fills the authorization page. Mirror the server's
	// trimming and UTF-16 length limit here so an over-long name is rejected
	// before it costs a session; the server would reject it anyway.
	robotName := strings.TrimSpace(opts.RobotName)
	if utf16Len(robotName) > maxRobotNameUnits {
		return nil, failure(InvalidOptions, "validate")
	}
	// WelcomeMessage mirrors the server the same way, but with its own rule:
	// trimmed first, and counted in Unicode code points rather than UTF-16
	// units, with 500 or more rejected.
	welcomeMessage := strings.TrimSpace(opts.WelcomeMessage)
	if utf8.RuneCountInString(welcomeMessage) >= maxWelcomeMessageRunes {
		return nil, failure(InvalidOptions, "validate")
	}
	if opts.Timeout == 0 {
		opts.Timeout = defaultTimeout
	}
	end := c.now().Add(opts.Timeout)
	if err := c.check(ctx, end, "validate"); err != nil {
		return nil, err
	}
	initBody := map[string]any{}
	if opts.Source != nil {
		initBody["source"] = *opts.Source
	}
	initSent := c.now()
	init, err := c.post(ctx, end, "init", initBody)
	if err != nil {
		return nil, err
	}
	nonce, ok := requiredString(init, "nonce")
	nonceTTL, ttlOK := seconds(init, "expires_in")
	if !ok || !ttlOK {
		return nil, failure(ProtocolError, "init")
	}
	if err := c.check(ctx, earlier(end, initSent.Add(nonceTTL)), "begin"); err != nil {
		return nil, err
	}
	beginBody := map[string]any{"nonce": nonce, "mode": opts.Mode}
	if opts.Mode == HTTPS {
		beginBody["outgoing_url"] = opts.OutgoingURL
	}
	if settings := robotSettings(robotName); settings != "" {
		beginBody["settings"] = settings
	}
	// Top-level on purpose: settings carries only defaultRobotName.
	if welcomeMessage != "" {
		beginBody["welcome_message"] = welcomeMessage
	}
	beginSent := c.now()
	begin, err := c.post(ctx, end, "begin", beginBody)
	if err != nil {
		return nil, err
	}
	deviceCode, deviceOK := requiredString(begin, "device_code")
	userCode, userOK := requiredString(begin, "user_code")
	verificationURI, uriOK := requiredString(begin, "verification_uri")
	completeURI, completeOK := requiredString(begin, "verification_uri_complete")
	deviceTTL, deviceTTLOK := seconds(begin, "expires_in")
	interval, intervalOK := seconds(begin, "interval")
	if !deviceOK || !userOK || !uriOK || !completeOK || !deviceTTLOK || !intervalOK ||
		!validHTTPS(verificationURI) || !validHTTPS(completeURI) {
		return nil, failure(ProtocolError, "begin")
	}
	end = earlier(end, beginSent.Add(deviceTTL))
	if err := c.check(ctx, end, "callback"); err != nil {
		return nil, err
	}
	remaining := c.remaining(ctx, end)
	qr := QRCode{
		URL: completeURI, VerificationURI: verificationURI, UserCode: userCode,
		ExpiresIn: int64(remaining / time.Second), ExpiresAt: c.now().Add(remaining).UnixMilli(),
	}
	if err := c.notify(ctx, end, func() error { return opts.OnQRCode(qr) }); err != nil {
		return nil, err
	}
	var last State
	for {
		if err := c.pause(ctx, end, interval); err != nil {
			return nil, err
		}
		poll, err := c.post(ctx, end, "poll", map[string]any{"device_code": deviceCode})
		if err != nil {
			return nil, err
		}
		s, ok := requiredString(poll, "status")
		state := State(s)
		if !ok {
			return nil, failure(ProtocolError, "poll")
		}
		var creds *Credentials
		switch state {
		case Waiting, Scanned, Creating, Selecting, Publishing, Approving, Fail, Expired:
		case Success:
			creds, err = credentials(poll, opts.Mode, deviceCode)
			if err != nil {
				return nil, err
			}
		default:
			return nil, failure(ProtocolError, "poll")
		}
		if state != last && opts.OnState != nil {
			if err := c.notify(ctx, end, func() error { return opts.OnState(state) }); err != nil {
				return nil, err
			}
		}
		last = state
		if err := c.check(ctx, end, "poll"); err != nil {
			return nil, err
		}
		switch state {
		case Success:
			if opts.OnScopeGrantReady != nil && opts.Source != nil && strings.TrimSpace(*opts.Source) != "" {
				link, err := BuildScopeGrantLink(creds.ClientID, opts.Source)
				if err != nil {
					return nil, err
				}
				info := ScopeGrantInfo{ClientID: creds.ClientID, Source: opts.Source, URL: link}
				if err := c.notify(ctx, end, func() error { return opts.OnScopeGrantReady(info) }); err != nil {
					return nil, err
				}
			}
			return creds, nil
		case Fail:
			return nil, failure(RegistrationFailed, "poll")
		case Expired:
			return nil, failure(SessionExpired, "poll")
		}
	}
}

// FetchRobotName returns the current, effective robot name of an already
// completed registration session by re-polling deviceCode once. Within the
// device code's validity (7200 s from begin) the server answers SUCCESS with
// the name as it is right now, so it changes after a rename in the admin
// console; that response may also repeat the credentials, which are discarded.
// A missing, null or blank robot_name yields "", nil.
//
// This is a read-only query: exactly one POST /app/registration/poll carrying
// only device_code, with no init, begin or retry. It is bounded by ctx and
// Config.RequestTimeout only. A blank deviceCode or nil ctx is INVALID_OPTIONS
// at validate, as is a ctx that is already cancelled or expired (ABORTED /
// TIMEOUT) with no request. FAIL and EXPIRED, which is what an expired device
// code reports, are SESSION_EXPIRED at poll; every other status, including the
// intermediate states of a still-running session and unknown values, is
// PROTOCOL_ERROR. HTTP, errcode, JSON, transport and timeout handling match
// the poll stage of Register. Neither the result nor the error carries
// deviceCode or anything else from the response.
func (c *Client) FetchRobotName(ctx context.Context, deviceCode string) (string, error) {
	if ctx == nil || strings.TrimSpace(deviceCode) == "" {
		return "", failure(InvalidOptions, "validate")
	}
	// post derives a session budget from end and, when that budget is the
	// shorter limit, reports a timeout as the session's TIMEOUT. There is no
	// session here, so pass a deadline that never binds: the request is then
	// bounded by ctx and Config.RequestTimeout alone and a timeout is
	// REQUEST_TIMEOUT (request) or TIMEOUT (ctx deadline).
	end := c.now().Add(math.MaxInt64)
	if err := c.check(ctx, end, "validate"); err != nil {
		return "", err
	}
	poll, err := c.post(ctx, end, "poll", map[string]any{"device_code": deviceCode})
	if err != nil {
		return "", err
	}
	status, ok := requiredString(poll, "status")
	if !ok {
		return "", failure(ProtocolError, "poll")
	}
	switch State(status) {
	case Success:
		// Only robot_name is read; every other field, credentials included,
		// is left behind with the response map.
		return robotNameFrom(poll)
	case Fail, Expired:
		return "", failure(SessionExpired, "poll")
	default:
		return "", failure(ProtocolError, "poll")
	}
}

func (c *Client) notify(ctx context.Context, end time.Time, callback func() error) (err error) {
	if err = c.check(ctx, end, "callback"); err != nil {
		return err
	}
	defer func() {
		if recover() != nil {
			err = failure(CallbackError, "callback")
		}
	}()
	if callback() != nil {
		return failure(CallbackError, "callback")
	}
	return c.check(ctx, end, "callback")
}

func (c *Client) pause(ctx context.Context, end time.Time, interval time.Duration) error {
	if err := c.check(ctx, end, "poll"); err != nil {
		return err
	}
	remaining := c.remaining(ctx, end)
	if remaining <= 0 {
		return failure(Timeout, "poll")
	}
	if interval > remaining {
		interval = remaining
	}
	waitCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	err := c.wait(waitCtx, interval)
	if checkErr := c.check(ctx, end, "poll"); checkErr != nil {
		return checkErr
	}
	if waitCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return failure(Timeout, "poll")
	}
	if err != nil {
		return failure(TransportError, "poll")
	}
	return nil
}

func requiredString(m map[string]any, key string) (string, bool) {
	s, ok := m[key].(string)
	return s, ok && strings.TrimSpace(s) != ""
}

// Limit remote integer seconds to a representable time.Duration. Fractional
// and exponent notation are rejected, rather than rounded or overflowed.
func seconds(m map[string]any, key string) (time.Duration, bool) {
	n, ok := m[key].(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil || i <= 0 || i > math.MaxInt64/int64(time.Second) {
		return 0, false
	}
	return time.Duration(i) * time.Second, true
}

func credentials(m map[string]any, requested Mode, deviceCode string) (*Credentials, error) {
	id, idOK := requiredString(m, "client_id")
	secret, secretOK := requiredString(m, "client_secret")
	if !idOK || !secretOK {
		return nil, failure(ProtocolError, "poll")
	}
	mode := requested
	if value, exists := m["mode"]; exists {
		s, ok := value.(string)
		if !ok || Mode(s) != requested {
			return nil, failure(ProtocolError, "poll")
		}
		mode = Mode(s)
	} else if requested != Stream {
		return nil, failure(ProtocolError, "poll")
	}
	result := &Credentials{ClientID: id, ClientSecret: secret, Mode: mode, DeviceCode: deviceCode}
	for key, target := range map[string]*string{
		"agent_id": &result.AgentID, "robot_code": &result.RobotCode, "unified_app_id": &result.UnifiedAppID,
	} {
		if value, exists := m[key]; exists {
			s, ok := value.(string)
			if !ok {
				return nil, failure(ProtocolError, "poll")
			}
			*target = s
		}
	}
	// The effective name comes from the response only, never from the
	// pre-filled Options.RobotName.
	name, err := robotNameFrom(m)
	if err != nil {
		return nil, err
	}
	result.RobotName = name
	for key, target := range map[string]*string{
		"user_id": &result.UserID, "corp_id": &result.CorpID,
	} {
		value, exists := m[key]
		if !exists || value == nil {
			continue
		}
		s, ok := value.(string)
		if !ok {
			return nil, failure(ProtocolError, "poll")
		}
		if strings.TrimSpace(s) != "" {
			*target = s
		}
	}
	return result, nil
}

// robotNameFrom reads the optional robot_name of a SUCCESS poll response: it
// is the published, effective robot name and, unlike the opaque IDs,
// informational, so a missing, null or blank value means "not returned" rather
// than a protocol violation; any other JSON type still is one. A non-blank
// value is returned exactly as received; the host decides on trimming.
func robotNameFrom(m map[string]any) (string, error) {
	value, exists := m["robot_name"]
	if !exists || value == nil {
		return "", nil
	}
	name, ok := value.(string)
	if !ok {
		return "", failure(ProtocolError, "poll")
	}
	if strings.TrimSpace(name) == "" {
		return "", nil
	}
	return name, nil
}

// maxRobotNameUnits is the server's limit for defaultRobotName in UTF-16 code
// units, not bytes or runes.
const maxRobotNameUnits = 64

// maxWelcomeMessageRunes is the server's exclusive upper bound for the trimmed
// welcome_message in Unicode code points: 499 pass, 500 fail. Unlike
// defaultRobotName this is neither UTF-16 units nor bytes, so an emoji is one.
const maxWelcomeMessageRunes = 500

// utf16Len reports the length of s in UTF-16 code units, which is how the
// server measures defaultRobotName (Java String.length()): runes outside the
// Basic Multilingual Plane, such as emoji, occupy two units. The standard
// library has no utf16.RuneCountInString, so this is the equivalent. Invalid
// UTF-8 bytes each count as the single U+FFFD that encoding/json substitutes.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// robotSettings renders the optional begin-request `settings` field for a
// pre-filled robot name: a JSON *string* (not a nested object) carrying only
// defaultRobotName. An empty result means "not provided; omit the field".
// The name must already be trimmed and length-checked by the caller.
func robotSettings(name string) string {
	if name == "" {
		return ""
	}
	// Only a map[string]string is marshaled, so this cannot fail.
	settings, _ := json.Marshal(map[string]string{"defaultRobotName": name})
	return string(settings)
}

func (c *Client) transportFailure(ctx, reqCtx context.Context, end time.Time, stage string, sessionLimited bool, cause error) error {
	if err := c.check(ctx, end, stage); err != nil {
		return err
	}
	if sessionLimited && (reqCtx.Err() != nil || errors.Is(cause, context.DeadlineExceeded)) {
		return failure(Timeout, stage)
	}
	if stage == "init" {
		return failure(InitOutcomeUnknown, stage)
	}
	if stage == "begin" {
		return failure(BeginOutcomeUnknown, stage)
	}
	if errors.Is(reqCtx.Err(), context.DeadlineExceeded) || errors.Is(cause, context.DeadlineExceeded) {
		return failure(RequestTimeout, stage)
	}
	return failure(TransportError, stage)
}

func (c *Client) post(ctx context.Context, end time.Time, stage string, body map[string]any) (map[string]any, error) {
	if err := c.check(ctx, end, stage); err != nil {
		return nil, err
	}
	budget := c.remaining(ctx, end)
	if budget <= 0 {
		return nil, failure(Timeout, stage)
	}
	sessionLimited := budget <= c.requestTimeout
	if !sessionLimited {
		budget = c.requestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	// Only internally constructed, JSON-safe maps reach this function.
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/app/registration/"+stage, bytes.NewReader(payload))
	if err != nil {
		return nil, failure(ProtocolError, stage)
	}
	// NewRequest installs GetBody for bytes.Reader by default. Clear it so the
	// standard HTTP/1 transport cannot silently replay a failed POST.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return nil, c.transportFailure(ctx, reqCtx, end, stage, sessionLimited, err)
	}
	defer response.Body.Close()
	if err := c.check(ctx, end, stage); err != nil {
		return nil, err
	}
	if reqCtx.Err() != nil {
		return nil, c.transportFailure(ctx, reqCtx, end, stage, sessionLimited, reqCtx.Err())
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &Error{Code: HTTPError, Stage: stage, HTTPStatus: response.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, c.maxBody+1))
	if err != nil {
		return nil, c.transportFailure(ctx, reqCtx, end, stage, sessionLimited, err)
	}
	if err := c.check(ctx, end, stage); err != nil {
		return nil, err
	}
	if reqCtx.Err() != nil {
		return nil, c.transportFailure(ctx, reqCtx, end, stage, sessionLimited, reqCtx.Err())
	}
	if int64(len(raw)) > c.maxBody {
		return nil, failure(ProtocolError, stage)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var result map[string]any
	if decoder.Decode(&result) != nil || result == nil {
		return nil, failure(ProtocolError, stage)
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, failure(ProtocolError, stage)
	}
	n, ok := result["errcode"].(json.Number)
	if !ok {
		return nil, failure(ProtocolError, stage)
	}
	// Check mathematical zero without float underflow (e.g. 1e-9999).
	mantissa := strings.FieldsFunc(string(n), func(r rune) bool { return r == 'e' || r == 'E' })[0]
	if strings.Trim(mantissa, "-0.") != "" {
		err := failure(APIError, stage)
		if code, parseErr := n.Int64(); parseErr == nil {
			err.ServerCode = &code
		}
		return nil, err
	}
	return result, nil
}
