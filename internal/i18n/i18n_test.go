package i18n

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var verbPattern = regexp.MustCompile(`%[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z%]`)

func TestCatalogHasEveryLanguage(t *testing.T) {
	for key, m := range catalog {
		for lang, text := range map[string]string{"zh-CN": m.hans, "zh-HK": m.hant, "en": m.en} {
			if strings.TrimSpace(text) == "" {
				t.Errorf("%s: %s text is empty", key, lang)
			}
		}
	}
}

func TestCatalogPlaceholdersMatch(t *testing.T) {
	for key, m := range catalog {
		want := verbPattern.FindAllString(m.hans, -1)
		for lang, text := range map[string]string{"zh-HK": m.hant, "en": m.en} {
			if got := verbPattern.FindAllString(text, -1); !slices.Equal(got, want) {
				t.Errorf("%s: %s placeholders %v, zh-CN has %v", key, lang, got, want)
			}
		}
		for lang, text := range map[string]string{"zh-CN": m.hans, "zh-HK": m.hant, "en": m.en} {
			if strings.HasSuffix(text, "\n") != strings.HasSuffix(m.hans, "\n") {
				t.Errorf("%s: %s trailing newline differs from zh-CN", key, lang)
			}
		}
	}
}

// Hong Kong text uses Traditional characters and Hong Kong written terms.
func TestHongKongWording(t *testing.T) {
	simplifiedOnly := []rune("连务实关启认证书络项时运进对为开设网读写败误态应请该无发从与执显择数据过续检测这个会经缓载删错语启录码伪备复态级户")
	taiwanTerms := []string{"軟體", "網路", "資料夾", "預設值", "登錄", "伺服端", "記憶體", "螢幕"}
	for key, m := range catalog {
		for _, r := range simplifiedOnly {
			if strings.ContainsRune(m.hant, r) {
				t.Errorf("%s: zh-HK text contains Simplified character %q: %s", key, r, m.hant)
			}
		}
		for _, term := range taiwanTerms {
			if strings.Contains(m.hant, term) {
				t.Errorf("%s: zh-HK text uses Taiwan term %q: %s", key, term, m.hant)
			}
		}
	}
}

var keyUse = regexp.MustCompile(`i18n\.(?:T|Errorf|Error)\("([^"]+)"`)

// Every key used by the CLI exists, and the catalog keeps no unused keys.
func TestCatalogKeysMatchUsage(t *testing.T) {
	used := map[string]bool{}
	for _, dir := range []string{"../../cmd/inferlink", "../connector"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range keyUse.FindAllStringSubmatch(string(data), -1) {
				used[m[1]] = true
				if _, ok := catalog[m[1]]; !ok {
					t.Errorf("%s uses unknown key %q", filepath.ToSlash(file), m[1])
				}
			}
		}
	}
	for key := range catalog {
		if !used[key] {
			t.Errorf("catalog key %q is not used", key)
		}
	}
}

func TestDetect(t *testing.T) {
	for _, tt := range []struct {
		env  map[string]string
		want Lang
	}{
		{nil, Hans},
		{map[string]string{"LANG": "C"}, Hans},
		{map[string]string{"LANG": "C.UTF-8"}, Hans},
		{map[string]string{"LANG": "POSIX"}, Hans},
		{map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, Hans},
		{map[string]string{"INFERLINK_LANG": "en", "LC_ALL": "zh_HK.UTF-8"}, En},
		{map[string]string{"INFERLINK_LANG": "  ", "LC_ALL": "zh_HK.UTF-8"}, Hant},
		{map[string]string{"LC_MESSAGES": "zh_TW.UTF-8", "LANG": "en_US.UTF-8"}, Hant},
		{map[string]string{"LANG": "zh_MO"}, Hant},
		{map[string]string{"LANG": "zh-Hant"}, Hant},
		{map[string]string{"LANG": "zh_HK.Big5-HKSCS"}, Hant},
		{map[string]string{"LANG": "zh-Hans-HK"}, Hans},
		{map[string]string{"LANG": "zh_CN.GB18030"}, Hans},
		{map[string]string{"LANG": "zh"}, Hans},
		{map[string]string{"LANG": "de_DE@euro"}, En},
		{map[string]string{"LANG": "en"}, En},
	} {
		got := Detect(func(name string) string { return tt.env[name] })
		if got != tt.want {
			t.Errorf("Detect(%v) = %s, want %s", tt.env, got, tt.want)
		}
	}
}

func TestErrorSentinelFollowsLanguage(t *testing.T) {
	t.Cleanup(func() { Set(Hans) })
	sentinel := Error("daemon.already_running")
	Set(En)
	if sentinel.Error() != "The instance is already running" {
		t.Fatalf("en sentinel = %q", sentinel.Error())
	}
	Set(Hant)
	if sentinel.Error() != "實例已在執行中" {
		t.Fatalf("zh-HK sentinel = %q", sentinel.Error())
	}
}
