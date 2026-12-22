package main

// A small evaluator for GitHub's `if:` and `${{ }}` expressions, so a condition
// is judged by its answer and not by how it is spelled. What it does not know
// is an error, never a guess.

import (
	"fmt"
	"regexp"
	"strings"
)

var tokenPattern = regexp.MustCompile(`^(?:'(?:[^']|'')*'|&&|\|\||==|!=|[!(),]|[A-Za-z0-9_][A-Za-z0-9_.*-]*)`)

type evaluator struct {
	tokens []string
	pos    int
	// lookup answers a context such as `github.event_name`.
	lookup func(path string) (any, error)
	// call answers a status function; the others are answered here.
	call func(name string) (any, bool)
	// status is set when a status function was used.
	status bool
	err    error
}

func (e *evaluator) fail(format string, args ...any) any {
	if e.err == nil {
		e.err = fmt.Errorf(format, args...)
	}
	return ""
}

func (e *evaluator) peek() string {
	if e.pos < len(e.tokens) {
		return e.tokens[e.pos]
	}
	return ""
}

func (e *evaluator) accept(token string) bool {
	if e.peek() != token {
		return false
	}
	e.pos++
	return true
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return v != ""
	}
	return false
}

func text(v any) string { return fmt.Sprint(v) }

func (e *evaluator) or() any {
	left := e.and()
	for e.accept("||") {
		right := e.and()
		if !truthy(left) {
			left = right
		}
	}
	return left
}

func (e *evaluator) and() any {
	left := e.compare()
	for e.accept("&&") {
		right := e.compare()
		if truthy(left) {
			left = right
		}
	}
	return left
}

func (e *evaluator) compare() any {
	left := e.unary()
	for {
		switch {
		case e.accept("=="):
			left = strings.EqualFold(text(left), text(e.unary()))
		case e.accept("!="):
			left = !strings.EqualFold(text(left), text(e.unary()))
		default:
			return left
		}
	}
}

func (e *evaluator) unary() any {
	if e.accept("!") {
		return !truthy(e.unary())
	}
	if e.accept("(") {
		v := e.or()
		if !e.accept(")") {
			return e.fail("missing )")
		}
		return v
	}
	token := e.peek()
	e.pos++
	switch {
	case token == "":
		return e.fail("the expression ends early")
	case token[0] == '\'':
		return strings.ReplaceAll(token[1:len(token)-1], "''", "'")
	case token == "true" || token == "false":
		return token == "true"
	case token[0] >= '0' && token[0] <= '9':
		return token
	case e.accept("("):
		return e.function(token)
	}
	v, err := e.lookup(token)
	if err != nil {
		return e.fail("%v", err)
	}
	return v
}

func (e *evaluator) function(name string) any {
	var args []string
	for !e.accept(")") {
		args = append(args, text(e.or()))
		if !e.accept(",") && e.peek() != ")" {
			return e.fail("bad arguments to %s", name)
		}
	}
	if v, ok := e.call(name); ok {
		e.status = true
		return v
	}
	switch {
	case name == "hashFiles":
		return "hash(" + strings.Join(args, ",") + ")"
	case name == "contains" && len(args) == 2:
		return strings.Contains(strings.ToLower(args[0]), strings.ToLower(args[1]))
	case name == "startsWith" && len(args) == 2:
		return strings.HasPrefix(strings.ToLower(args[0]), strings.ToLower(args[1]))
	case name == "endsWith" && len(args) == 2:
		return strings.HasSuffix(strings.ToLower(args[0]), strings.ToLower(args[1]))
	}
	return e.fail("function %s is not known to this check", name)
}

func (e *evaluator) evaluate(source string) (any, error) {
	e.tokens, e.pos, e.err, e.status = nil, 0, nil, false
	for rest := strings.TrimSpace(source); rest != ""; {
		token := tokenPattern.FindString(rest)
		if token == "" {
			return nil, fmt.Errorf("cannot read %q", rest)
		}
		e.tokens = append(e.tokens, token)
		rest = strings.TrimSpace(rest[len(token):])
	}
	v := e.or()
	if e.err == nil && e.pos < len(e.tokens) {
		e.fail("unexpected %q", e.peek())
	}
	return v, e.err
}

var embedded = regexp.MustCompile(`\$\{\{(.*?)\}\}`)

// condition evaluates an `if:`, which GitHub joins with success() unless it
// uses a status function itself.
func (e *evaluator) condition(source string, success bool) (bool, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return success, nil
	}
	if m := embedded.FindStringSubmatch(source); m != nil && m[0] == source {
		source = m[1]
	}
	v, err := e.evaluate(source)
	return truthy(v) && (e.status || success), err
}

// interpolate fills in every ${{ }} of a value.
func (e *evaluator) interpolate(value string) (string, error) {
	var first error
	out := embedded.ReplaceAllStringFunc(value, func(m string) string {
		v, err := e.evaluate(embedded.FindStringSubmatch(m)[1])
		if err != nil && first == nil {
			first = err
		}
		return text(v)
	})
	return out, first
}
