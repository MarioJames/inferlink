package i18n_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// userFacingDirs hold the connector CLI's terminal text. Every Chinese string
// there must come from the catalog; a line may opt out only with the marker
// "i18n:ignore" and a reason (wire messages, JSON contract matching).
var userFacingDirs = []string{"../../cmd/inferlink", "../connector"}

func TestNoHardcodedChineseInCLI(t *testing.T) {
	for _, dir := range userFacingDirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatalf("no Go files found in %s", dir)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for i, text := range strings.Split(string(data), "\n") {
				line := i + 1
				if strings.Contains(text, "i18n:ignore") {
					continue
				}
				if strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
					t.Errorf("%s:%d hardcodes Chinese text; add a catalog key in internal/i18n instead:\n\t%s",
						filepath.ToSlash(file), line, strings.TrimSpace(text))
				}
			}
		}
	}
}
