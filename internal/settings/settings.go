// Package settings reads and writes the OptionSettings line of PalWorldSettings.ini.
package settings

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Option is one key=value pair from OptionSettings.
type Option struct {
	Key   string `json:"key"`
	Type  string `json:"type"` // string, bool, number, raw
	Value any    `json:"value"`
}

const prefix = "OptionSettings=("

var (
	numberRe = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	keyRe    = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// ErrNoOptions means the file has no OptionSettings line (the server hasn't generated it yet).
var ErrNoOptions = errors.New("OptionSettings line not found in PalWorldSettings.ini")

// Parse extracts the options from the ini file's text.
func Parse(ini string) ([]Option, error) {
	body, ok := optionBody(ini)
	if !ok {
		return nil, ErrNoOptions
	}
	var out []Option
	for _, item := range split(body) {
		k, v, found := strings.Cut(item, "=")
		if !found {
			continue
		}
		out = append(out, classify(k, v))
	}
	return out, nil
}

// Get returns one option's value as text, without quotes.
func Get(ini, key string) (string, bool) {
	opts, err := Parse(ini)
	if err != nil {
		return "", false
	}
	for _, o := range opts {
		if o.Key == key {
			return fmt.Sprint(o.Value), true
		}
	}
	return "", false
}

func optionBody(ini string) (string, bool) {
	for _, line := range strings.Split(ini, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, prefix) {
			body := line[len(prefix):]
			if i := strings.LastIndex(body, ")"); i >= 0 {
				body = body[:i]
			}
			return body, true
		}
	}
	return "", false
}

// split breaks on commas outside quotes and parentheses.
func split(body string) []string {
	var items []string
	var sb strings.Builder
	depth, inQuote := 0, false
	for _, ch := range body {
		switch {
		case ch == '"':
			inQuote = !inQuote
		case !inQuote && ch == '(':
			depth++
		case !inQuote && ch == ')':
			depth--
		case ch == ',' && !inQuote && depth == 0:
			items = append(items, sb.String())
			sb.Reset()
			continue
		}
		sb.WriteRune(ch)
	}
	if sb.Len() > 0 {
		items = append(items, sb.String())
	}
	return items
}

func classify(k, v string) Option {
	switch {
	case len(v) >= 2 && strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`):
		return Option{Key: k, Type: "string", Value: v[1 : len(v)-1]}
	case strings.EqualFold(v, "True") || strings.EqualFold(v, "False"):
		return Option{Key: k, Type: "bool", Value: strings.EqualFold(v, "True")}
	case numberRe.MatchString(v):
		return Option{Key: k, Type: "number", Value: v}
	default:
		return Option{Key: k, Type: "raw", Value: v}
	}
}

// Render returns ini with its OptionSettings line rebuilt from opts, keeping every other line.
func Render(ini string, opts []Option) (string, error) {
	parts := make([]string, 0, len(opts))
	for _, o := range opts {
		s, err := format(o)
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	newLine := prefix + strings.Join(parts, ",") + ")"
	lines := strings.Split(ini, "\n")
	replaced := false
	for i, line := range lines {
		cr := strings.HasSuffix(line, "\r")
		if strings.HasPrefix(strings.TrimRight(line, "\r"), prefix) {
			lines[i] = newLine
			if cr {
				lines[i] += "\r"
			}
			replaced = true
		}
	}
	if !replaced {
		return "", ErrNoOptions
	}
	return strings.Join(lines, "\n"), nil
}

func format(o Option) (string, error) {
	if !keyRe.MatchString(o.Key) {
		return "", fmt.Errorf("invalid setting name %q", o.Key)
	}
	v := fmt.Sprint(o.Value)
	if strings.ContainsAny(v, "\r\n") {
		return "", fmt.Errorf("%s cannot contain line breaks", o.Key)
	}
	switch o.Type {
	case "string":
		return fmt.Sprintf(`%s="%s"`, o.Key, strings.ReplaceAll(v, `"`, "")), nil
	case "bool":
		b := false
		switch x := o.Value.(type) {
		case bool:
			b = x
		case string:
			b = strings.EqualFold(x, "true")
		}
		if b {
			return o.Key + "=True", nil
		}
		return o.Key + "=False", nil
	case "number":
		if !numberRe.MatchString(v) {
			return "", fmt.Errorf("%s must be a number", o.Key)
		}
		return o.Key + "=" + v, nil
	case "raw":
		if strings.Count(v, "(") != strings.Count(v, ")") {
			return "", fmt.Errorf("%s has unbalanced parentheses", o.Key)
		}
		return o.Key + "=" + v, nil
	}
	return "", fmt.Errorf("%s has unknown type %q", o.Key, o.Type)
}
