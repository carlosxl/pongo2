package pongo2

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// FilterFunction is the type filter functions must fulfil
type FilterFunction func(in *Value, param *Value) (out *Value, err *Error)

var filters map[string]FilterFunction

func init() {
	filters = make(map[string]FilterFunction)
}

// FilterExists returns true if the given filter is already registered
func FilterExists(name string) bool {
	_, existing := filters[name]
	return existing
}

// RegisterFilter registers a new filter. If there's already a filter with the same. You usually
// want to call this function in the filter's init() function:
//
//	http://golang.org/doc/effective_go.html#init
func RegisterFilter(name string, fn FilterFunction) error {
	if FilterExists(name) {
		return fmt.Errorf("filter with name '%s' is already registered", name)
	}
	filters[name] = fn
	return nil
}

// ReplaceFilter replaces an already registered filter with a new implementation. Use this
// function with caution since it allows you to change existing filter behaviour.
func ReplaceFilter(name string, fn FilterFunction) error {
	if !FilterExists(name) {
		return fmt.Errorf("filter with name '%s' does not exist (therefore cannot be overridden)", name)
	}
	filters[name] = fn
	return nil
}

// MustApplyFilter behaves like ApplyFilter, but panics on an error.
func MustApplyFilter(name string, value *Value, param *Value) *Value {
	val, err := ApplyFilter(name, value, param)
	if err != nil {
		panic(err)
	}
	return val
}

// ApplyFilter applies a filter to a given value using the given parameters.
// Returns a *pongo2.Value or an error.
func ApplyFilter(name string, value *Value, param *Value) (*Value, *Error) {
	fn, existing := filters[name]
	if !existing {
		return nil, &Error{
			Sender:    "applyfilter",
			OrigError: fmt.Errorf("filter with name '%s' not found", name),
		}
	}

	// Make sure param is a *Value
	if param == nil {
		param = AsValue(nil)
	}

	return fn(value, param)
}

type filterCall struct {
	token *Token

	name      string
	parameter IEvaluator

	filterFunc FilterFunction
}

func (fc *filterCall) Execute(v *Value, ctx *ExecutionContext) (*Value, *Error) {
	var param *Value
	var err *Error

	if fc.parameter != nil {
		param, err = fc.parameter.Evaluate(ctx)
		if err != nil {
			return nil, err
		}
	} else {
		param = AsValue(nil)
	}

	charged, err := ctx.chargeFilterBefore(fc.name, v, param, fc.token)
	if err != nil {
		return nil, err
	}

	filteredValue, err := fc.filterFunc(v, param)
	if err != nil {
		return nil, err.updateFromTokenIfNeeded(ctx.template, fc.token)
	}
	if err := ctx.chargeFilterAfter(charged, filteredValue, fc.token); err != nil {
		return nil, err
	}
	return filteredValue, nil
}

// chargeFilterBefore charges ctx's meter, if any, for the value filter name
// is about to build from in and param, when its size follows from them (see
// estimateFilterResult). It reports whether it charged, so that
// chargeFilterAfter does not charge the value again.
func (ctx *ExecutionContext) chargeFilterBefore(name string, in, param *Value, token *Token) (bool, *Error) {
	if ctx.Meter == nil {
		return false, nil
	}
	size, ok := estimateFilterResult(name, in, param)
	if !ok {
		return false, nil
	}
	return true, ctx.chargeValue(size, token)
}

// chargeFilterAfter charges ctx's meter, if any, for the value a filter
// returned, unless chargeFilterBefore charged it already.
func (ctx *ExecutionContext) chargeFilterAfter(charged bool, out *Value, token *Token) *Error {
	if ctx.Meter == nil || charged {
		return nil
	}
	return ctx.chargeValue(EstimateSize(out), token)
}

// estimateFilterResult is the size of the value a filter is about to build,
// for the filters whose result size follows from their input and parameter
// and can exceed both: charged before the filter runs, so the value is never
// built past the meter.
func estimateFilterResult(name string, in, param *Value) (int, bool) {
	switch name {
	case "center", "ljust", "rjust":
		width := param.Integer()
		if length := len(in.String()); width < length {
			width = length
		}
		return width, true
	case "add":
		if in.IsString() || param.IsString() {
			return len(in.String()) + len(param.String()), true
		}
		return 0, false
	case "join":
		// The separator is repeated once between every two items (runes of
		// a string), so the result can grow with the square of the input.
		if !in.CanSlice() {
			return 0, false
		}
		sep := len(param.String())
		if in.IsString() {
			s := in.String()
			return len(s) + max(utf8.RuneCountInString(s)-1, 0)*sep, true
		}
		return EstimateSize(in) + max(in.Len()-1, 0)*sep, true
	case "stringformat":
		return estimateStringformat(param.String(), in), true
	default:
		return 0, false
	}
}

// maxFormatWidth is the largest width or precision fmt accepts; it prints
// a short error in place of a verb that asks for more.
const maxFormatWidth = 1000000

// estimateStringformat bounds what fmt.Sprintf(format, arg) builds: the
// format's literal bytes and, for each verb, the argument's length plus the
// verb's width and precision. A verb can name the argument again
// ("%10[1]d"), so the argument is counted once per verb.
func estimateStringformat(format string, arg *Value) int {
	argLen := len(arg.String())
	size := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			size++
			continue
		}
		verb := argLen
		inIndex := false
	scan:
		for i++; i < len(format); i++ {
			switch c := format[i]; {
			case c == '[':
				inIndex = true
			case c == ']':
				inIndex = false
			case c >= '0' && c <= '9':
				n := 0
				for ; i < len(format) && format[i] >= '0' && format[i] <= '9'; i++ {
					if n <= maxFormatWidth {
						n = n*10 + int(format[i]-'0')
					}
				}
				i--
				if !inIndex {
					// A number outside brackets is a width or a precision.
					verb += min(n, maxFormatWidth)
				}
			case c == '*':
				n := arg.Integer()
				if n < 0 {
					n = -n
				}
				verb += min(n, maxFormatWidth)
			case strings.IndexByte("+-# .", c) >= 0:
				// A flag or the precision's dot.
			case c == '%':
				verb = 1
				break scan
			default:
				break scan
			}
		}
		size += verb
	}
	return size
}

// Filter = IDENT | IDENT ":" FilterArg | IDENT "|" Filter
func (p *Parser) parseFilter() (*filterCall, *Error) {
	identToken := p.MatchType(TokenIdentifier)

	// Check filter ident
	if identToken == nil {
		return nil, p.Error("Filter name must be an identifier.", nil)
	}

	filter := &filterCall{
		token: identToken,
		name:  identToken.Val,
	}

	// Get the appropriate filter function and bind it
	filterFn, exists := filters[identToken.Val]
	if !exists {
		return nil, p.Error(fmt.Sprintf("Filter '%s' does not exist.", identToken.Val), identToken)
	}

	filter.filterFunc = filterFn

	// Check for filter-argument (2 tokens needed: ':' ARG)
	if p.Match(TokenSymbol, ":") != nil {
		if p.Peek(TokenSymbol, "}}") != nil {
			return nil, p.Error("Filter parameter required after ':'.", nil)
		}

		// Get filter argument expression
		v, err := p.parseVariableOrLiteral()
		if err != nil {
			return nil, err
		}
		filter.parameter = v
	}

	return filter, nil
}
