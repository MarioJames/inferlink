package main

import (
	"bytes"
	"context"
	"os"
	"testing"
)

func TestConfirmAutostartPromptFollowsLanguage(t *testing.T) {
	for _, tt := range []struct {
		lang          string
		systemService bool
		want          string
	}{
		{"zh-CN", true, "是否将推理连接设为开机自启？[y/N] "},
		{"zh-CN", false, "是否配置推理连接自动启动？用户级服务默认在登录后启动。[y/N] "},
		{"zh-HK", true, "是否將推理連線設為開機時自動啟動？[y/N] "},
		{"zh-HK", false, "是否設定推理連線自動啟動？使用者層級服務預設在登入後啟動。[y/N] "},
		{"en", true, "Start the inference connection automatically at boot? [y/N] "},
		{"en", false, "Start the inference connection automatically? User services start after you sign in by default. [y/N] "},
	} {
		t.Run(tt.lang, func(t *testing.T) {
			setLocaleEnv(t, map[string]string{"INFERLINK_LANG": tt.lang})
			// Run a command so the CLI applies the language, as it does in main.
			runCommand(t, "list", "--state-root", t.TempDir())
			for _, answer := range []string{"\n", "", "n\n", "yes please\n"} {
				tty := &fakeTTY{in: bytes.NewBufferString(answer)}
				if confirmAutostart(tty, tt.systemService) {
					t.Fatalf("answer %q must decline (default is No)", answer)
				}
				if got := tty.out.String(); got != tt.want {
					t.Fatalf("prompt = %q, want %q", got, tt.want)
				}
			}
			tty := &fakeTTY{in: bytes.NewBufferString("Y\n")}
			if !confirmAutostart(tty, tt.systemService) {
				t.Fatal("answer Y must accept")
			}
		})
	}
}

// When stdout is a pipe, the question is never asked and nothing is written.
func TestOfferAutostartSkipsNonTerminal(t *testing.T) {
	setLocaleEnv(t, map[string]string{"INFERLINK_LANG": "en"})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var errOut bytes.Buffer
	if err := offerAutostart(context.Background(), t.TempDir(), "", w, &errOut); err != nil {
		t.Fatalf("offerAutostart on a pipe = %v", err)
	}
	w.Close()
	var piped bytes.Buffer
	_, _ = piped.ReadFrom(r)
	if piped.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("offerAutostart wrote to a pipe: out=%q err=%q", piped.String(), errOut.String())
	}
	var buf bytes.Buffer
	if err := offerAutostart(context.Background(), t.TempDir(), "", &buf, &errOut); err != nil || buf.Len() != 0 {
		t.Fatalf("offerAutostart on a buffer = %v, out=%q", err, buf.String())
	}
}

type fakeTTY struct {
	in  *bytes.Buffer
	out bytes.Buffer
}

func (f *fakeTTY) Read(p []byte) (int, error)  { return f.in.Read(p) }
func (f *fakeTTY) Write(p []byte) (int, error) { return f.out.Write(p) }
