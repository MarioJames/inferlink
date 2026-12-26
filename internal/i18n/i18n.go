// Package i18n holds the connector CLI's terminal text in Simplified Chinese,
// Hong Kong Traditional Chinese and English.
//
// The language comes from INFERLINK_LANG, then LC_ALL, LC_MESSAGES and LANG
// (the first non-empty value wins). zh-TW, zh-HK, zh-MO and zh-Hant select
// Traditional Chinese; other zh values select Simplified Chinese; any other
// language selects English. Unset, C and POSIX keep Simplified Chinese, the
// connector's original language.
package i18n

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// Lang is a supported terminal language.
type Lang int32

const (
	Hans Lang = iota // Simplified Chinese (default)
	Hant             // Hong Kong Traditional Chinese
	En               // English
)

func (l Lang) String() string {
	switch l {
	case Hant:
		return "zh-HK"
	case En:
		return "en"
	default:
		return "zh-CN"
	}
}

// EnvVars lists the variables consulted, in priority order.
var EnvVars = []string{"INFERLINK_LANG", "LC_ALL", "LC_MESSAGES", "LANG"}

var current atomic.Int32

// Detect picks the language from the environment through getenv.
func Detect(getenv func(string) string) Lang {
	for _, name := range EnvVars {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return parse(value)
		}
	}
	return Hans
}

func parse(value string) Lang {
	tag := value
	if i := strings.IndexAny(tag, ".@"); i >= 0 {
		tag = tag[:i] // drop encoding (.UTF-8) and modifier (@euro)
	}
	tag = strings.ToLower(strings.ReplaceAll(tag, "_", "-"))
	switch {
	case tag == "" || tag == "c" || tag == "posix":
		return Hans
	case tag == "zh" || strings.HasPrefix(tag, "zh-"):
		for _, sub := range strings.Split(tag, "-")[1:] {
			if sub == "hans" {
				return Hans
			}
		}
		for _, sub := range strings.Split(tag, "-")[1:] {
			switch sub {
			case "hant", "tw", "hk", "mo":
				return Hant
			}
		}
		return Hans
	default:
		return En
	}
}

// Set selects the language used by T, Errorf and Error.
func Set(l Lang) { current.Store(int32(l)) }

// Current reports the selected language.
func Current() Lang { return Lang(current.Load()) }

// Text formats key in language l.
func Text(l Lang, key string, args ...any) string {
	format := lookup(l, key)
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// T formats key in the current language.
func T(key string, args ...any) string { return Text(Current(), key, args...) }

// Errorf formats key in the current language as an error; %w wraps as in
// fmt.Errorf.
func Errorf(key string, args ...any) error {
	return fmt.Errorf(lookup(Current(), key), args...)
}

// Error is a comparable error whose text follows the current language at the
// time it is printed, so it can serve as a sentinel for errors.Is.
type Error string

func (e Error) Error() string { return T(string(e)) }

func lookup(l Lang, key string) string {
	m, ok := catalog[key]
	if !ok {
		return key
	}
	switch l {
	case Hant:
		return m.hant
	case En:
		return m.en
	default:
		return m.hans
	}
}

// msg is one catalog entry. Entries are written as unkeyed literals so that a
// missing language is a compile error.
type msg struct{ hans, hant, en string }
