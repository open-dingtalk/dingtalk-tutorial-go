package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// sessionData is every simulated session or credential value the mock puts on
// the wire; none of them may reach the example's output.
var sessionData = []string{"demo-secret", "demo-id", "demo-device", "demo-user", "demo-nonce", "demo-agent", "demo-robot", "demo-app"}

func TestHelpAndOfflineMock(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"--mock"}, {"--mock", "--mode", "HTTPS", "--outgoing-url", "https://example.test/callback"}} {
		var out bytes.Buffer
		if code := run(context.Background(), args, &out); code != 0 {
			t.Fatalf("exit %d: %s", code, out.String())
		}
		text := out.String()
		if len(args) == 0 || args[0] == "--help" {
			if !strings.Contains(text, "--welcome-message TEXT") {
				t.Fatal("help does not list --welcome-message")
			}
			continue
		}
		if !strings.Contains(text, "注册完成") {
			t.Fatal("offline mock did not finish")
		}
		if !strings.Contains(text, "https://example.test/verify?demo") {
			t.Fatal("offline mock did not show the verification link to the user")
		}
		// The mock also demonstrates the read-only name query, labelled as
		// simulated rather than server-returned, and prints no welcome
		// message unless one was provided.
		for _, want := range []string{"机器人名称（模拟）： MOCK 机器人", "当前机器人名称（模拟）： MOCK 机器人（已改名）", "模拟数据，非服务端返回"} {
			if !strings.Contains(text, want) {
				t.Fatalf("output lacks %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "欢迎语") {
			t.Fatal("welcome message line printed without --welcome-message")
		}
		if strings.Contains(text, "服务端返回的生效名称") {
			t.Fatal("mock output presented a simulated name as server-returned")
		}
		for _, sensitive := range sessionData {
			if strings.Contains(text, sensitive) {
				t.Fatal("example printed session data or credentials")
			}
		}
	}
}

func TestMockRobotNamePrintedWithoutSecrets(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"requested name is trimmed and echoed", []string{"--mock", "--robot-name", "  灵跃  "}, "灵跃"},
		{"special characters survive", []string{"--mock", "--robot-name", `引号" \ 换行\n 😀 <b>&</b>`}, `引号" \ 换行\n 😀 <b>&</b>`},
		{"no name uses the fixed mock name", []string{"--mock"}, "MOCK 机器人"},
		{"blank name counts as not provided", []string{"--mock", "--robot-name", "   "}, "MOCK 机器人"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := run(context.Background(), tc.args, &out); code != 0 {
				t.Fatalf("exit %d: %s", code, out.String())
			}
			text := out.String()
			for _, want := range []string{"注册完成", "机器人名称（模拟）： " + tc.want} {
				if !strings.Contains(text, want) {
					t.Fatalf("output lacks %q:\n%s", want, text)
				}
			}
			if strings.Contains(text, "服务端返回的生效名称") {
				t.Fatal("mock output presented a simulated name as server-returned")
			}
			for _, sensitive := range sessionData {
				if strings.Contains(text, sensitive) {
					t.Fatal("example printed session data or credentials")
				}
			}
		})
	}
}

func TestMockWelcomeMessageAndNameQuery(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		want        []string
		welcomeLine bool
	}{
		{"robot name and welcome message", []string{"--mock", "--robot-name", "灵跃", "--welcome-message", "  你好  "},
			[]string{"机器人名称（模拟）： 灵跃", `欢迎语（模拟：`, `："你好"`, "当前机器人名称（模拟）： 灵跃（已改名）"}, true},
		{"special characters survive", []string{"--mock", "--robot-name", "灵跃", "--welcome-message", "引号\" \\ 换行\n 😀 <b>&</b>"},
			[]string{"机器人名称（模拟）： 灵跃", `欢迎语（模拟：`, `："引号\" \\ 换行\n 😀 <b>&</b>"`, "灵跃（已改名）"}, true},
		{"blank welcome message counts as not provided", []string{"--mock", "--robot-name", "灵跃", "--welcome-message", " \u3000 "},
			[]string{"机器人名称（模拟）： 灵跃", "灵跃（已改名）"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := run(context.Background(), tc.args, &out); code != 0 {
				t.Fatalf("exit %d: %s", code, out.String())
			}
			text := out.String()
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("output lacks %q:\n%s", want, text)
				}
			}
			if strings.Contains(text, "欢迎语（模拟") != tc.welcomeLine {
				t.Fatal("welcome message line presence does not follow --welcome-message")
			}
			if strings.Contains(text, "服务端返回的生效名称") {
				t.Fatal("mock output presented simulated data as server-returned")
			}
			for _, sensitive := range sessionData {
				if strings.Contains(text, sensitive) {
					t.Fatal("example printed session data or credentials")
				}
			}
		})
	}
}

func TestInvalidArgsDoNotEchoInputs(t *testing.T) {
	for _, args := range [][]string{
		{"--mock", "--run"}, {"--mode", "STREAM"}, {"--unknown=secret-private"},
		{"--timeout=secret-private"}, {"--mock", "--mode", "secret-private"},
		{"--mock", "--mode", "HTTPS", "--outgoing-url", "http://secret-private.test"},
		{"--mock", "--request-timeout", "-1s"}, {"--mock", "secret-private"},
		{"--mock", "--robot-name", strings.Repeat("secret-private", 10)},
		{"--mock", "--welcome-message", strings.Repeat("secret-private", 50)},
		{"--mock", "--robot-name", "灵跃", "--welcome-message", strings.Repeat("secret-private ", 40)},
	} {
		var out bytes.Buffer
		if code := run(context.Background(), args, &out); code == 0 {
			t.Fatal("invalid args accepted")
		}
		if strings.Contains(out.String(), "secret-private") {
			t.Fatal("raw flag input leaked")
		}
	}
}

func TestRunIsExplicitAndWarnsButPreCancelledDoesNotConnect(t *testing.T) {
	for _, args := range [][]string{{"--run"}, {"--run", "--welcome-message", "welcome-private"}} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out bytes.Buffer
		if code := run(ctx, args, &out); code != 1 {
			t.Fatal("pre-cancelled online example should fail without I/O")
		}
		text := out.String()
		if !strings.Contains(text, "警告") || !strings.Contains(text, "欢迎语") || !strings.Contains(text, "ABORTED") {
			t.Fatal("missing online warning or safe cancellation result")
		}
		// A custom message is announced, because the creator will receive it,
		// but never echoed, and --run never re-polls on its own.
		if strings.Contains(text, "提示：已提供 --welcome-message") != (len(args) == 3) {
			t.Fatal("welcome message notice does not follow --welcome-message")
		}
		if strings.Contains(text, "welcome-private") || strings.Contains(text, "已改名") {
			t.Fatal("online example echoed the message or re-polled")
		}
	}
}
