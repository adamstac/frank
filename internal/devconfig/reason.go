package devconfig

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/pelletier/go-toml/v2"
)

const (
	maxReasonRunes  = 200
	maxListed       = 5
	maxListedRunes  = 400
	maxNestedTables = 8
)

type mistakes struct{ reasons []string }

func (m *mistakes) add(reason string) { m.reasons = append(m.reasons, reason) }

func (m *mistakes) check(err error) {
	if err != nil {
		m.add(err.Error())
	}
}

func (m *mistakes) addUnknown(unknown *toml.StrictMissingError) {
	named := map[string]bool{}
	for i := range unknown.Errors {
		key := unknown.Errors[i].Key()
		follows := false
		for n := 1; n <= min(len(key), maxNestedTables); n++ {
			follows = follows || named[strings.Join(key[:n], "\x00")]
		}
		if follows {
			continue
		}
		if len(key) <= maxNestedTables {
			named[strings.Join(key, "\x00")] = true
		}
		line, _ := unknown.Errors[i].Position()
		m.add(fmt.Sprintf("line %d: unknown setting %s", line, keyText(key)))
	}
}

type setting struct {
	key   toml.Key
	value any
}

func (m *mistakes) lookup(tables []setting, name string) (found []setting) {
	last := name[strings.LastIndexByte(name, '.')+1:]
	for _, table := range tables {
		values, _ := table.value.(map[string]any)
		if value, ok := values[last]; ok {
			found = append(found, setting{append(slices.Clone(table.key), last), value})
		}
		var others []string
		for written := range values {
			if written != last && strings.ToLower(written) == last {
				others = append(others, written)
			}
		}
		slices.Sort(others)
		for _, written := range others {
			key := append(slices.Clone(table.key), written)
			m.add("unknown setting " + keyText(key) + "; it must be written " + name)
			found = append(found, setting{key, values[written]})
		}
	}
	return found
}

func text(found []setting) string {
	if len(found) == 0 {
		return ""
	}
	value, _ := found[0].value.(string)
	return value
}

func (m *mistakes) err() error {
	if len(m.reasons) == 0 {
		return nil
	}
	text := m.reasons[0]
	for i, reason := range m.reasons[1:] {
		listed := i + 1
		if listed == maxListed || len([]rune(text))+len([]rune(reason)) > maxListedRunes-len("; ; and 1000000 more") {
			return fmt.Errorf("%s; and %d more", text, len(m.reasons)-listed)
		}
		text += "; " + reason
	}
	return errors.New(text)
}

func systemReason(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return errors.New("unknown system error")
}

func tomlReason(data []byte, err error) error {
	var typed *toml.DecodeError
	if !errors.As(err, &typed) {
		return errors.New("it is not valid TOML")
	}

	var untyped map[string]any
	var syntax *toml.DecodeError
	if errors.As(toml.Unmarshal(data, &untyped), &syntax) {
		line, _ := syntax.Position()
		return fmt.Errorf("line %d: %s", line, printable(strings.TrimPrefix(syntax.Error(), "toml: ")))
	}
	line, _ := typed.Position()
	name, want := expected(typed.Key())
	return fmt.Errorf("line %d: %s must be %s", line, name, want)
}

func expected(key toml.Key) (name, want string) {
	for i := range key {
		switch name = strings.ToLower(keyText(key[:i+1])); name {
		case "dev.server_package", "dev.server_origin", "dev.vite.directory", "dev.vite.origin":
			return name, "a quoted string"
		}
	}
	return name, "a table, written [" + name + "]"
}

func keyText(key toml.Key) string {
	parts := make([]string, len(key))
	for i, part := range key {
		parts[i] = part
		if part == "" || strings.IndexFunc(part, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) >= 0 {
			parts[i] = strconv.Quote(part)
		}
	}
	return printable(strings.Join(parts, "."))
}

func printable(text string) string {
	var b strings.Builder
	count := 0
	for _, r := range text {
		if count == maxReasonRunes {
			b.WriteString("...")
			break
		}
		count++
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	return b.String()
}
