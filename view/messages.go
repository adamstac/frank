package view

import (
	"errors"
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"strconv"
	"strings"
	texttemplate "text/template"
	"unicode"
	"unicode/utf8"
)

const (
	maxListedTemplates = 10
	maxSuggestions     = 3

	minContainedLength = 3
	maxAddedLength     = 2
)

var executionLocation = regexp.MustCompile(`^template: ([^:\n]+)(:[0-9]+:[0-9]+): executing "`)

var escapeLocation = regexp.MustCompile(`^html/template:([^:\n]+)(:[0-9]+(?::[0-9]+)?): `)

type definitions struct {
	names []string

	files map[string]string
}

func definitionsOf(templates *template.Template) *definitions {
	defined := &definitions{files: map[string]string{}}
	for _, t := range templates.Templates() {
		if t.Tree == nil {
			continue
		}
		defined.files[t.Name()] = t.Tree.ParseName
		if t.Name() != "" {
			defined.names = append(defined.names, t.Name())
		}
	}
	slices.Sort(defined.names)
	return defined
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)

func unknownTemplateMessage(name string, defined []string) string {
	unknown := "the template name is not defined; "
	var similar []string
	if name == "" {
		unknown = "a template name is required; "
	} else if plainName.MatchString(name) {
		unknown = fmt.Sprintf("template %q is not defined; ", name)
		similar = similarNames(name, defined)
	}
	if len(similar) > 0 {
		return unknown + "did you mean " + strings.Join(similar, " or ") + "?"
	}
	if len(defined) == 0 {
		return unknown + "no templates are defined; parse them before view.New"
	}
	listed := make([]string, 0, maxListedTemplates)
	for _, known := range defined[:min(len(defined), maxListedTemplates)] {
		listed = append(listed, strconv.Quote(known))
	}
	message := unknown + "defined templates are " + strings.Join(listed, ", ")
	if more := len(defined) - len(listed); more > 0 {
		message += fmt.Sprintf(" and %d more", more)
	}
	return message
}

func similarNames(name string, defined []string) []string {
	var similar, partial []string
	for _, known := range defined {
		switch {
		case strings.EqualFold(known, name):
			similar = append(similar, strconv.Quote(known))
		case similarByPart(name, known):
			partial = append(partial, strconv.Quote(known))
		}
	}
	if len(similar) == 0 {
		similar = partial
	}
	if len(similar) > maxSuggestions {
		return nil
	}
	return similar
}

func similarByPart(name, declared string) bool {
	nameLength, declaredLength := utf8.RuneCountInString(name), utf8.RuneCountInString(declared)
	if min(nameLength, declaredLength) < minContainedLength {
		return false
	}
	if strings.Contains(declared, name) {
		return true
	}
	return strings.HasSuffix(name, "/"+declared) ||
		strings.Contains(name, declared) && nameLength-declaredLength <= maxAddedLength
}

func executeMessage(name string, files map[string]string, err error) string {
	return fmt.Sprintf("template %q failed%s; unwrap this error for the reason", name, failureLocation(files, err))
}

func failureLocation(files map[string]string, err error) string {
	location, file := knownLocation(files, err)
	if !utf8.ValidString(file) || strings.ContainsFunc(file, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return ""
	}
	return location
}

func knownLocation(files map[string]string, err error) (location, file string) {
	if m := executionLocation.FindStringSubmatch(err.Error()); m != nil {
		var failed texttemplate.ExecError
		if !errors.As(err, &failed) {
			return "", ""
		}
		inner, _, _ := strings.Cut(failed.Name, "$htmltemplate_")
		if parsed, ok := files[inner]; !ok || parsed != m[1] || strings.Contains(parsed, "%") {
			return "", ""
		}
		return fmt.Sprintf(" at %s%s in %q", m[1], m[2], inner), m[1]
	}
	if m := escapeLocation.FindStringSubmatch(err.Error()); m != nil {
		for _, file := range files {
			if file == m[1] {
				return " at " + m[1] + m[2], file
			}
		}
	}
	return "", ""
}
