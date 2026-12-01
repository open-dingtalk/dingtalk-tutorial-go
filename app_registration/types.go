// Package registration implements the standalone DingTalk QR registration flow.
// It does not retry requests or start any messaging connection.
package registration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Mode selects the application's message delivery mechanism.
type Mode string

const (
	Stream Mode = "STREAM"
	HTTPS  Mode = "HTTPS"
)

// State is a server-reported registration state.
type State string

const (
	Waiting    State = "WAITING"
	Scanned    State = "SCANNED"
	Creating   State = "CREATING"
	Selecting  State = "SELECTING"
	Publishing State = "PUBLISHING"
	Approving  State = "APPROVING"
	Success    State = "SUCCESS"
	Fail       State = "FAIL"
	Expired    State = "EXPIRED"
)

// Code is a stable, non-sensitive error category.
type Code string

const (
	InvalidOptions      Code = "INVALID_OPTIONS"
	Aborted             Code = "ABORTED"
	Timeout             Code = "TIMEOUT"
	RequestTimeout      Code = "REQUEST_TIMEOUT"
	InitOutcomeUnknown  Code = "INIT_OUTCOME_UNKNOWN"
	BeginOutcomeUnknown Code = "BEGIN_OUTCOME_UNKNOWN"
	TransportError      Code = "TRANSPORT_ERROR"
	HTTPError           Code = "HTTP_ERROR"
	APIError            Code = "API_ERROR"
	ProtocolError       Code = "PROTOCOL_ERROR"
	CallbackError       Code = "CALLBACK_ERROR"
	RegistrationFailed  Code = "REGISTRATION_FAILED"
	SessionExpired      Code = "SESSION_EXPIRED"
)

// Error never retains a request, response body, URL, callback/transport cause,
// or credentials. Use errors.As to inspect its safe fields. There is no Unwrap.
type Error struct {
	Code       Code   `json:"code"`
	Stage      string `json:"stage"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	ServerCode *int64 `json:"serverCode,omitempty"`
}

func (e *Error) Error() string {
	if e.Code == InitOutcomeUnknown || e.Code == BeginOutcomeUnknown {
		return fmt.Sprintf("%s at %s: outcome unknown; do not blindly retry registration", e.Code, e.Stage)
	}
	return fmt.Sprintf("%s at %s", e.Code, e.Stage)
}

// QRCode is delivered exactly once, after a validated begin response. URL is
// the unmodified verification_uri_complete. ExpiresIn is rounded down; zero
// means less than one second remains. ExpiresAt is display-only Unix millis.
// This contains sensitive session information: do not log or persist it.
type QRCode struct {
	URL             string
	VerificationURI string
	UserCode        string
	ExpiresIn       int64
	ExpiresAt       int64
}

// Credentials exposes actual values to the host, but default formatting and
// JSON serialization redact them. Explicit access to fields is NOT redacted.
//
// RobotName is the published, effective robot name as returned by the server
// on SUCCESS. It is empty when the server did not return one (old session,
// failed dependency, robot taken offline, ...). It is never inferred from the
// pre-filled Options.RobotName, which the user may change on the page.
//
// UserID and CorpID are the staffId of the user who completed authorization
// and the corpId of the organization owning the application, respectively.
// They come only from SUCCESS's user_id and corp_id. Empty means not provided;
// they never replace the permission page's operator identity checks.
//
// DeviceCode is the session's device code from the begin response, always set
// on success. It is session-sensitive exactly like the secrets above and is
// redacted by the same representations; it is what FetchRobotName needs to
// re-query the current robot name.
type Credentials struct {
	ClientID     string `json:"-"`
	ClientSecret string `json:"-"`
	AgentID      string `json:"-"`
	RobotCode    string `json:"-"`
	UnifiedAppID string `json:"-"`
	RobotName    string `json:"-"`
	UserID       string `json:"-"`
	CorpID       string `json:"-"`
	DeviceCode   string `json:"-"`
	Mode         Mode   `json:"-"`
}

func (Credentials) String() string   { return "Credentials{[REDACTED]}" }
func (Credentials) GoString() string { return "Credentials{[REDACTED]}" }
func (Credentials) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Credentials string `json:"credentials"`
	}{"[REDACTED]"})
}

// ScopeGrantInfo identifies an existing internal application and preserves the
// registration source for the permission-grant guidance page. It deliberately
// contains no client secret, device code, operator identity or scope list.
// Opening URL and granting permissions are always left to the operator.
type ScopeGrantInfo struct {
	ClientID string
	Source   *string
	URL      string
}

// Options applies to a single registration. Zero Timeout means two hours.
// Callbacks are synchronous, short notifications; they must not block. Their
// errors and panics become CALLBACK_ERROR without retaining their content.
//
// RobotName optionally pre-fills the robot name shown on the authorization
// page; the user may change it there, so it is not the effective name (see
// Credentials.RobotName). A whitespace-only name means "not provided". After
// trimming, more than 64 UTF-16 code units (emoji count as two) is
// INVALID_OPTIONS at the validate stage, before any request is made.
//
// WelcomeMessage optionally customizes the greeting that the platform has the
// new robot send to the creator in a single chat once the application is
// created or connected and published (or approved). Sending is a weak
// dependency of the server: a failure only gets logged there and never
// changes the registration result, and whether it is sent is not
// configurable. Without it the platform uses its pre-configured text or the
// default template. It travels as the top-level begin field
// welcome_message, independent of RobotName and never inside settings. A
// whitespace-only message means "not provided"; after trimming, 500 or more
// Unicode code points (emoji count as one) is INVALID_OPTIONS at the validate
// stage, before any request is made.
//
// OnScopeGrantReady optionally receives the scope-grant guidance link after a
// fully validated SUCCESS result and a successful SUCCESS OnState callback. It
// is skipped when the original Source is nil or blank. The callback only
// delivers a link: it must not be interpreted as permission already granted,
// and this package never opens the link or grants permissions automatically.
type Options struct {
	Source            *string
	Mode              Mode
	OutgoingURL       string
	Timeout           time.Duration
	RobotName         string
	WelcomeMessage    string
	OnQRCode          func(QRCode) error
	OnState           func(State) error
	OnScopeGrantReady func(ScopeGrantInfo) error
}

// Config configures an independent client. Zero values select safe defaults.
// Transport must not retry requests. Transport and Wait must honor context
// cancellation/deadlines. Now must be a
// concurrency-safe monotonic clock (normally time.Now). A fake Wait should
// advance the fake clock; real HTTP deadlines are derived from remaining time.
// Injected dependencies must be safe if the client is used concurrently.
type Config struct {
	Transport        http.RoundTripper
	Now              func() time.Time
	Wait             func(context.Context, time.Duration) error
	RequestTimeout   time.Duration
	MaxResponseBytes int64
}
