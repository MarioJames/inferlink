package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

var localeEnvVars = []string{"INFERLINK_LANG", "LC_ALL", "LC_MESSAGES", "LANG"}

// setLocaleEnv clears every variable that selects the CLI language and then
// applies the given values, so the host locale never leaks into a test.
func setLocaleEnv(t *testing.T, values map[string]string) {
	t.Helper()
	for _, name := range localeEnvVars {
		t.Setenv(name, values[name])
	}
}

func runCommand(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := command(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestHelpFollowsLanguage(t *testing.T) {
	for _, tt := range []struct {
		lang string
		want string
	}{
		{"zh-CN", "inferlink 私有推理连接器"},
		{"zh-HK", "inferlink 私有推理連接器"},
		{"en", "inferlink private inference connector"},
	} {
		t.Run(tt.lang, func(t *testing.T) {
			setLocaleEnv(t, map[string]string{"INFERLINK_LANG": tt.lang})
			out, _, code := runCommand(t, "--help")
			if code != 0 || !strings.HasPrefix(out, tt.want) {
				t.Fatalf("help (%s) = code %d, out %q; want prefix %q", tt.lang, code, out, tt.want)
			}
		})
	}
}

// Output written to a pipe or buffer (not a terminal) is localized the same way.
func TestLanguageSelectionAndFallback(t *testing.T) {
	const (
		hans = "未配对"
		hant = "未配對"
		en   = "Not paired"
	)
	for _, tt := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"nothing set keeps Simplified Chinese", nil, hans},
		{"LANG=C keeps Simplified Chinese", map[string]string{"LANG": "C"}, hans},
		{"LANG=POSIX keeps Simplified Chinese", map[string]string{"LANG": "POSIX"}, hans},
		{"LC_ALL=C.UTF-8 wins over LANG", map[string]string{"LC_ALL": "C.UTF-8", "LANG": "en_US.UTF-8"}, hans},
		{"INFERLINK_LANG wins over LC_ALL", map[string]string{"INFERLINK_LANG": "en", "LC_ALL": "zh_CN.UTF-8"}, en},
		{"LC_ALL wins over LC_MESSAGES", map[string]string{"LC_ALL": "zh_HK.UTF-8", "LC_MESSAGES": "en_US.UTF-8"}, hant},
		{"LC_MESSAGES wins over LANG", map[string]string{"LC_MESSAGES": "en_GB.UTF-8", "LANG": "zh_CN.UTF-8"}, en},
		{"zh_TW", map[string]string{"LANG": "zh_TW.UTF-8"}, hant},
		{"zh-HK", map[string]string{"INFERLINK_LANG": "zh-HK"}, hant},
		{"zh_MO", map[string]string{"LANG": "zh_MO.UTF-8"}, hant},
		{"zh-Hant", map[string]string{"INFERLINK_LANG": "zh-Hant"}, hant},
		{"zh-Hant-HK", map[string]string{"INFERLINK_LANG": "zh-Hant-HK"}, hant},
		{"zh_CN", map[string]string{"LANG": "zh_CN.UTF-8"}, hans},
		{"zh_SG", map[string]string{"LANG": "zh_SG.UTF-8"}, hans},
		{"bare zh", map[string]string{"INFERLINK_LANG": "zh"}, hans},
		{"zh-Hans", map[string]string{"INFERLINK_LANG": "zh-Hans"}, hans},
		{"en_US", map[string]string{"LANG": "en_US.UTF-8"}, en},
		{"other language falls back to English", map[string]string{"LANG": "fr_FR.UTF-8"}, en},
		{"Japanese falls back to English", map[string]string{"LANG": "ja_JP.UTF-8"}, en},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setLocaleEnv(t, tt.env)
			out, errOut, code := runCommand(t, "status", "--state-root", t.TempDir())
			if code != 0 || strings.TrimSpace(out) != tt.want {
				t.Fatalf("status = code %d, out %q, err %q; want %q", code, out, errOut, tt.want)
			}
		})
	}
}

func TestErrorsFollowLanguage(t *testing.T) {
	for _, tt := range []struct {
		lang string
		want string
	}{
		{"zh-CN", "connect 需要 --server"},
		{"zh-HK", "connect 需要 --server"},
		{"en", "connect requires --server"},
	} {
		t.Run(tt.lang, func(t *testing.T) {
			setLocaleEnv(t, map[string]string{"INFERLINK_LANG": tt.lang})
			_, errOut, code := runCommand(t, "connect", "--state-root", t.TempDir())
			if code != 1 || !strings.Contains(errOut, tt.want) {
				t.Fatalf("connect error (%s) = code %d, err %q; want %q", tt.lang, code, errOut, tt.want)
			}
		})
	}
	setLocaleEnv(t, map[string]string{"INFERLINK_LANG": "en"})
	_, errOut, code := runCommand(t, "bogus")
	if code != 1 || !strings.HasPrefix(errOut, `Unknown subcommand "bogus"`) {
		t.Fatalf("unknown subcommand (en) = code %d, err %q", code, errOut)
	}
}

// JSON output is a machine contract: its bytes, including the human-readable
// message and hint, never depend on the terminal language.
func TestJSONOutputIgnoresLanguage(t *testing.T) {
	cases := [][]string{
		{"connect", "--json"},
		{"status", "missing", "--json"},
		{"doctor", "missing", "--json"},
		{"start", "--all", "--json"},
		{"list", "--json"},
		{"status", "--json"},
		{"bogus", "--json"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			full := append(append([]string{}, args...), "--state-root", root)
			setLocaleEnv(t, nil)
			wantOut, wantErr, wantCode := runCommand(t, full...)
			for _, lang := range []string{"en", "zh-HK", "fr"} {
				setLocaleEnv(t, map[string]string{"INFERLINK_LANG": lang})
				out, errOut, code := runCommand(t, full...)
				if code != wantCode || out != wantOut || errOut != wantErr {
					t.Fatalf("%s: JSON output changed with language\n got code=%d out=%q err=%q\nwant code=%d out=%q err=%q",
						lang, code, out, errOut, wantCode, wantOut, wantErr)
				}
			}
		})
	}
	setLocaleEnv(t, map[string]string{"INFERLINK_LANG": "en"})
	out, _, _ := runCommand(t, "connect", "--json", "--state-root", t.TempDir())
	if !strings.Contains(out, "--json 需要与 --daemon 或 --pair-only 一起使用") {
		t.Fatalf("JSON message must keep its contract text, got %q", out)
	}
}
