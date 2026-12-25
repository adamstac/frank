package plaintext

import (
	"testing"
	"unicode"
)

func TestQuote(t *testing.T) {
	for value, want := range map[string]string{

		"":                  "",
		"song":              "song",
		"song page":         "song page",
		`the "best" song`:   `the "best" song`,
		`song"`:             `song"`,
		`a\b`:               `a\b`,
		"café":              "café",
		"日本":                "日本",
		"песня":             "песня",
		"'a'":               "'a'",
		"\ufffd":            "\ufffd",
		"a\nb":              `"a\nb"`,
		"a\tb":              `"a\tb"`,
		"a\rb":              `"a\rb"`,
		"a\x1b[31mb":        `"a\x1b[31mb"`,
		"a\x7fb":            `"a\x7fb"`,
		"a\u009bb":          `"a\u009bb"`,
		"a\u202eb":          `"a\u202eb"`,
		"a\u2066b":          `"a\u2066b"`,
		"a\u200bb":          `"a\u200bb"`,
		"a\u2028b":          `"a\u2028b"`,
		"a\u00a0b":          `"a\u00a0b"`,
		"a\U000e0041b":      `"a\U000e0041b"`,
		"a\xffb":            `"a\xffb"`,
		"a\u2800\u2800b":    "\"a\u2800\u2800b\"",
		"a\u3164b":          "\"a\u3164b\"",
		"a\uffa0b":          "\"a\uffa0b\"",
		"a\u115fb":          "\"a\u115fb\"",
		`"a"`:               `"\"a\""`,
		`"`:                 `"\""`,
		" a":                `" a"`,
		"a ":                `"a "`,
		" ":                 `" "`,
		"a  b":              `"a  b"`,
		"café \"x\" \\\n b": `"café \"x\" \\\n b"`,
		"\ufe0f":            "\"\ufe0f\"",
		"a \ufe00 b":        "\"a \ufe00 b\"",
		"a \U000e0100 b":    "\"a \U000e0100 b\"",
		"a \u180b b":        "\"a \u180b b\"",
		"a \u0301":          "\"a \u0301\"",
		"a\ufffcb":          "\"a\ufffcb\"",
		"a\U0001d159b":      "\"a\U0001d159b\"",
	} {
		if got := Quote(value); got != want {
			t.Errorf("Quote(%+q) = %s, want %s", value, got, want)
		}
	}
}

func TestQuoteKeepsOrdinaryText(t *testing.T) {
	for _, value := range []string{
		"admin:home", "cafe\u0301 menu", "葛\U000e0100城", "東京 駅", "ดี ที่", "हिन्दी नाम", "שלום", "❤️", "a ❤️ b", "👍🏽",
	} {
		if got := Quote(value); got != value {
			t.Errorf("Quote(%+q) = %s, want it unchanged", value, got)
		}
	}
}

func TestQuoteLeavesNoWideGap(t *testing.T) {
	for r := range rune(unicode.MaxRune + 1) {
		value := "a " + string(r) + " b"
		if got := Quote(value); got == value && (unicode.IsMark(r) || unicode.IsSpace(r)) {
			t.Errorf("Quote(%+q) is unchanged", value)
		}
	}
}

func TestFile(t *testing.T) {
	for name, want := range map[string]string{
		"app.go":         "app.go",
		"web/my café.go": "web/my café.go",
		"日本.go":          "日本.go",
		"a.go:3":         `"a.go:3"`,
		"a.go:3: b\n.go": `"a.go:3: b\n.go"`,
		"a  b.go":        `"a  b.go"`,
	} {
		if got := File(name); got != want {
			t.Errorf("File(%+q) = %s, want %s", name, got, want)
		}
	}
}
