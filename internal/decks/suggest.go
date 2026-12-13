package decks

import (
	"strings"
)

// The limits of Discord autocomplete: 25 choices, and 100 characters for
// the name and the value of a choice.
const (
	maxChoices   = 25
	maxChoiceLen = 100
)

// Choice is one autocomplete suggestion. Value is the whole query with the
// suggestion in place of the last term.
type Choice struct {
	Name  string
	Value string
}

// Suggest returns the suggestions for a query as the member types it. For
// the last term it suggests the field names that start with it, or, after
// "field:", the values of the field. The first choice is the query as
// typed, so the member can send it.
func Suggest(fields []Field, typed string) []Choice {
	var out choices

	typed = strings.TrimLeft(typed, " ")
	out.add(typed, typed)

	head, last := splitLast(typed)
	lower := strings.ToLower(last)

	if field, val, ok := strings.Cut(lower, ":"); ok {
		if f, found := find(fields, strings.TrimLeft(field, "-")); found {
			out.values(f, head+last[:len(field)+1], val)
		}

		return out
	}

	out.fields(fields, head, lower)

	return out
}

// choices is a list of suggestions within the Discord limits, without
// repeated values.
type choices []Choice

func (out *choices) add(name, value string) {
	if len(*out) >= maxChoices || len(value) > maxChoiceLen || value == "" {
		return
	}

	for _, c := range *out {
		if c.Value == value {
			return
		}
	}

	if r := []rune(name); len(r) > maxChoiceLen {
		name = string(r[:maxChoiceLen-1]) + "…"
	}

	*out = append(*out, Choice{Name: name, Value: value})
}

// values adds the values of f that start with val, or whose label does.
// prefix is the query before the value.
func (out *choices) values(f Field, prefix, val string) {
	for _, v := range f.Values {
		label := f.Labels[v]
		if !strings.HasPrefix(v, val) &&
			(len(label) < len(val) || !strings.EqualFold(label[:len(val)], val)) {
			continue
		}

		name := prefix + v
		if label != "" {
			name += " (" + label + ")"
		}

		out.add(name, prefix+v)
	}
}

// fields adds the fields whose name or alias starts with the last term. A
// "-" before the term negates it. head is the query before the term.
func (out *choices) fields(fields []Field, head, last string) {
	neg := ""
	if strings.HasPrefix(last, "-") {
		neg, last = "-", last[1:]
	}

	for _, f := range fields {
		if !strings.HasPrefix(f.Name, last) &&
			(f.Alias == "" || !strings.HasPrefix(f.Alias, last)) {
			continue
		}

		term := f.Name + ":"
		if f.Sub {
			term = f.Name + "("
		}

		name := head + neg + term
		if f.Desc != "" {
			name += " — " + f.Desc
		}

		out.add(name, head+neg+term)
	}
}

// splitLast splits a query before its last term. A space inside quotes or
// parentheses does not end a term.
func splitLast(s string) (head, last string) {
	depth, quoted, start := 0, false, 0

	for i, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ' ' && depth <= 0:
			start = i + 1
		}
	}

	return s[:start], s[start:]
}

func find(fields []Field, name string) (Field, bool) {
	for _, f := range fields {
		if f.Name == name || (f.Alias != "" && f.Alias == name) {
			return f, true
		}
	}

	return Field{}, false
}
