// Command register is an explicitly invoked online example. Tests never run it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	registration "example.com/dingtalk-app-registration"
)

// mockRobotName stands in for the effective robot name in --mock sessions
// that did not pre-fill one.
const mockRobotName = "MOCK 机器人"

func run(ctx context.Context, args []string, out io.Writer) int {
	flags := flag.NewFlagSet("register", flag.ContinueOnError)
	// Flag parsing errors may echo input; never forward them to output.
	flags.SetOutput(io.Discard)
	mock := flags.Bool("mock", false, "offline demonstration")
	online := flags.Bool("run", false, "explicitly invoke production registration")
	help := flags.Bool("help", false, "show help")
	mode := flags.String("mode", "STREAM", "STREAM or HTTPS")
	outgoing := flags.String("outgoing-url", "", "HTTPS callback URL (HTTPS mode only)")
	source := flags.String("source", "", "optional registration source")
	robotName := flags.String("robot-name", "", "optional robot name pre-filled on the authorization page")
	welcome := flags.String("welcome-message", "", "optional welcome message the new robot sends to the creator after publishing")
	total := flags.Duration("timeout", 2*time.Hour, "total registration budget")
	request := flags.Duration("request-timeout", 15*time.Second, "per-request timeout")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(out, "参数无效；运行 --help 查看帮助。")
		return 2
	}
	if len(args) == 0 || *help {
		fmt.Fprintln(out, "用法：register --mock | --run [--mode STREAM|HTTPS] [--outgoing-url HTTPS_URL] [--source SOURCE] [--robot-name NAME] [--welcome-message TEXT] [--timeout 2h] [--request-timeout 15s]")
		fmt.Fprintln(out, "默认只显示帮助；--mock 完全离线；只有 --run 才调用生产接口。验证链接仅在个人终端展示，请勿转发或采集日志。")
		return 0
	}
	if *mock == *online {
		fmt.Fprintln(out, "必须且只能选择 --mock 或 --run。")
		return 2
	}
	cfg := registration.Config{RequestTimeout: *request}
	var fake *mockTransport
	if *mock {
		// A single synchronous demo session: no real network or waiting.
		now := time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)
		cfg.Now = func() time.Time { return now }
		cfg.Wait = func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			now = now.Add(d)
			return nil
		}
		fake = &mockTransport{mode: registration.Mode(*mode)}
		cfg.Transport = fake
		fmt.Fprintln(out, "离线演示：不请求真实接口，不创建应用。")
	} else {
		fmt.Fprintln(out, "警告：线上注册可能创建或连接应用，并由平台发送欢迎语。本示例不启动消息通道，不输出或保存密钥。")
		// Announced, never echoed: raw flag input is not forwarded to output.
		if strings.TrimSpace(*welcome) != "" {
			fmt.Fprintln(out, "提示：已提供 --welcome-message；注册成功并发布（或审批通过）后，新机器人会把这段自定义文案单聊发给创建人。")
		}
	}
	client, err := registration.NewClient(cfg)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	defer client.CloseIdleConnections()
	opts := registration.Options{
		Mode: registration.Mode(*mode), OutgoingURL: *outgoing, Timeout: *total,
		// Only the pre-filled default for the authorization page; the effective
		// name is whatever the server returns on SUCCESS (creds.RobotName).
		RobotName: *robotName,
		// Sent as the top-level begin field welcome_message; the platform, not
		// this program, delivers it as the new robot's greeting.
		WelcomeMessage: *welcome,
		OnQRCode: func(qr registration.QRCode) error {
			// Intentional display to the current user, not telemetry. In a hosted
			// application replace this with a private UI; never log the QR object.
			fmt.Fprintln(out, "请在个人终端打开验证链接；勿转发或上传日志：")
			fmt.Fprintln(out, qr.URL)
			fmt.Fprintln(out, "有效本地验证窗口（秒）：", qr.ExpiresIn)
			return nil
		},
		OnState: func(state registration.State) error {
			fmt.Fprintln(out, "注册状态：", state)
			return nil
		},
		OnScopeGrantReady: func(info registration.ScopeGrantInfo) error {
			if *mock {
				fmt.Fprintln(out, "scope 权限补充引导链接（模拟；未打开、未授权）：")
			} else {
				fmt.Fprintln(out, "scope 权限补充引导链接（仅展示；未打开、未授权，可由有权限的操作者手动访问）：")
			}
			fmt.Fprintln(out, info.URL)
			fmt.Fprintln(out, "缺项、默认权限集及免审/需审和审批均由平台页面处理；此链接不代表权限已授予。")
			return nil
		},
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "source" {
			opts.Source = source
		}
	})
	creds, err := client.Register(ctx, opts)
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	fmt.Fprintln(out, "注册完成。")
	switch {
	case creds.RobotName == "":
		fmt.Fprintln(out, "服务端未返回机器人名称（可能缺失）；不要用 --robot-name 的预填值推断生效名称。")
	case *mock:
		fmt.Fprintln(out, "机器人名称（模拟）：", creds.RobotName)
	default:
		fmt.Fprintln(out, "机器人名称（服务端返回的生效名称）：", creds.RobotName)
	}
	if *mock {
		if fake.welcomeMessage != "" {
			fmt.Fprintf(out, "欢迎语（模拟：begin 请求体顶层 welcome_message，本演示不会真的发送）：%q\n", fake.welcomeMessage)
		}
		// Demonstrate the read-only name query a host can run after the robot
		// was renamed in the admin console. The mock answers this extra poll
		// with the renamed name and, like the real server, the credentials
		// again, which FetchRobotName discards.
		current, err := client.FetchRobotName(ctx, creds.DeviceCode)
		if err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		fmt.Fprintln(out, "再次 poll 查询当前名称（只发一次 poll，不 init / begin / 重试；以下为模拟数据，非服务端返回）：")
		if current == "" {
			fmt.Fprintln(out, "服务端未返回机器人名称（模拟）。")
		} else {
			fmt.Fprintln(out, "当前机器人名称（模拟）：", current)
		}
	}
	// --run deliberately stops here and never re-polls. To read the current
	// name later, call client.FetchRobotName(ctx, creds.DeviceCode) while the
	// device code is still valid (7200 s after begin): one POST to
	// /app/registration/poll, answered with the name as it is right now.
	return 0
}

// mockTransport answers the three registration requests from memory. It
// remembers the name pre-filled in the begin request and reports it back as
// robot_name on SUCCESS, the way the real server publishes the robot; a fixed
// fake name stands in when none was pre-filled. A poll after the first one is
// FetchRobotName's read-only query and is answered with the renamed name.
type mockTransport struct {
	mode           registration.Mode
	robotName      string
	welcomeMessage string
	polls          int
}

func (m *mockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	var request map[string]any
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		return nil, err
	}
	r.Body.Close()
	body := `{"errcode":0,"nonce":"demo-nonce","expires_in":60}`
	switch r.URL.Path {
	case "/app/registration/begin":
		m.robotName = preFilledRobotName(request["settings"])
		// welcome_message is a top-level begin field, never part of settings.
		if message, ok := request["welcome_message"].(string); ok {
			m.welcomeMessage = message
		}
		body = `{"errcode":0,"device_code":"demo-device","user_code":"demo-user","verification_uri":"https://example.test/verify","verification_uri_complete":"https://example.test/verify?demo","expires_in":120,"interval":1}`
	case "/app/registration/poll":
		mode := m.mode
		if mode == "" {
			mode = registration.Stream
		}
		// Mode is validated by Register before any request reaches this mock.
		name := m.robotName
		if name == "" {
			name = mockRobotName
		}
		// The first poll completes the registration. A later poll for the same
		// device_code is FetchRobotName's query: answer with the name as it is
		// after a rename in the admin console and, like the real server, the
		// credentials again, which the client must discard.
		if m.polls > 0 {
			name += "（已改名）"
		}
		m.polls++
		// Only a flat map of JSON-safe values is marshaled, so this cannot fail.
		payload, _ := json.Marshal(map[string]any{
			"errcode": 0, "status": "SUCCESS", "client_id": "demo-id", "client_secret": "demo-secret",
			"agent_id": "demo-agent", "robot_code": "demo-robot", "unified_app_id": "demo-app",
			"mode": mode, "robot_name": name,
		})
		body = string(payload)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

// preFilledRobotName extracts defaultRobotName from the begin request's
// settings field, which Register sends as a JSON string. It returns "" when
// the field is absent.
func preFilledRobotName(settings any) string {
	raw, ok := settings.(string)
	if !ok {
		return ""
	}
	var parsed map[string]string
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return ""
	}
	return parsed["defaultRobotName"]
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout))
}
