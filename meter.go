package pongo2

import (
	"bytes"
	"io"
	"reflect"
)

// Meter bounds what one execution of a template may cost: loop iterations,
// the size of the values it builds, the bytes it writes, and which functions
// it may call. An execution without a meter behaves exactly as before.
//
// A Meter's methods return an error to stop the execution; the execution
// fails with a *Error that wraps it, so errors.Is and errors.As find it.
//
// The meter does not cover everything a template can do. The templates
// extends and import name run under it, but include and ssi run theirs
// outside it: their loops, values and calls are not charged, only what they
// write to the output, and include builds all of it before writing. Filters
// and tags registered by the caller, and methods invoked implicitly while a
// value is printed (String, Error), do not reach CheckCall; such a filter is
// charged only for the value it returns. Callers running untrusted templates
// should BanTag include and ssi and restrict filters with BanFilter.
type Meter interface {
	// ChargeIteration is called before each iteration of a for loop.
	ChargeIteration() error
	// ChargeValue is called with the estimated size in bytes of a value a
	// filter, the + operator or a function call is about to build or has
	// returned. Filters whose result size follows from their arguments
	// (center, ljust, rjust, add, join, stringformat) are charged before
	// they run.
	ChargeValue(bytes int) error
	// ChargeOutput is called before bytes are written to the output.
	ChargeOutput(bytes int) error
	// CheckCall is called before a function is called. name is the
	// identifier called; topLevel is true only when it is a name of the
	// public context called directly with parentheses, and false for a
	// method of a value, a function a value holds, a name a tag assigned
	// (with, set, for), or a function referenced without parentheses, which
	// pongo2 calls all the same.
	CheckCall(name string, topLevel bool) error
}

// ExecuteWriterUnbufferedMetered is ExecuteWriterUnbuffered under meter: the
// execution charges meter as it runs and stops at the first error meter
// returns. A nil meter is ExecuteWriterUnbuffered.
func (tpl *Template) ExecuteWriterUnbufferedMetered(context Context, writer io.Writer, meter Meter) error {
	if meter == nil {
		return tpl.ExecuteWriterUnbuffered(context, writer)
	}
	parent, ctx, err := tpl.newContextForExecution(context)
	if err != nil {
		return err
	}
	ctx.Meter = meter
	mw := &meteredWriter{w: writer, meter: meter}
	if err := parent.root.Execute(ctx, mw); err != nil {
		return err
	}
	if mw.err != nil {
		return &Error{Template: tpl, Filename: tpl.name, Sender: "execution", OrigError: mw.err}
	}
	return nil
}

// meteredWriter charges the meter before it writes. Nodes do not read a
// write's error, so the first refusal is kept: nothing more is written, the
// next loop iteration stops, and the execution fails with it.
type meteredWriter struct {
	w     io.Writer
	meter Meter
	err   error
}

func (m *meteredWriter) Write(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	if err := m.meter.ChargeOutput(len(p)); err != nil {
		m.err = err
		return 0, err
	}
	return m.w.Write(p)
}

func (m *meteredWriter) WriteString(s string) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	if err := m.meter.ChargeOutput(len(s)); err != nil {
		m.err = err
		return 0, err
	}
	return io.WriteString(m.w, s)
}

// blockBuffer is the buffer a block tag (spaceless, filter, ifchanged), a
// macro or a block's super renders its body into before writing or returning
// the result. Under a meter the body's writes are charged as output as they
// happen, so a body cannot grow past the limit before the block ends; the
// result's own write to the outer writer is charged again, which only
// tightens the limit. Without a meter it is a plain buffer.
func (ctx *ExecutionContext) blockBuffer() (*bytes.Buffer, TemplateWriter) {
	buf := bytes.NewBuffer(make([]byte, 0, 1024)) // 1 KiB
	if ctx.Meter == nil {
		return buf, buf
	}
	return buf, &meteredWriter{w: buf, meter: ctx.Meter}
}

// blockRefused is the execution error of a block whose metered body was
// refused, or nil.
func (ctx *ExecutionContext) blockRefused(body TemplateWriter) *Error {
	if err := writeRefused(body); err != nil {
		return ctx.OrigError(err, nil)
	}
	return nil
}

// writeRefused is the refusal a metered writer kept, if writer is one.
func writeRefused(writer TemplateWriter) error {
	if mw, ok := writer.(*meteredWriter); ok {
		return mw.err
	}
	return nil
}

// chargeValue charges ctx's meter, if any, for a value of bytes.
func (ctx *ExecutionContext) chargeValue(bytes int, token *Token) *Error {
	if ctx.Meter == nil {
		return nil
	}
	if err := ctx.Meter.ChargeValue(bytes); err != nil {
		return ctx.OrigError(err, token)
	}
	return nil
}

// valueSizeDepth bounds how deep EstimateSize looks into nested values.
const valueSizeDepth = 4

// EstimateSize is a cheap estimate of the bytes v holds: a string's length,
// the sum of a list's or map's items (8 bytes for any other scalar), looking
// at most a few levels deep.
func EstimateSize(v *Value) int {
	if v == nil {
		return 0
	}
	return estimateReflectSize(v.getResolvedValue(), valueSizeDepth)
}

func estimateReflectSize(rv reflect.Value, depth int) int {
	const scalar = 8
	if !rv.IsValid() {
		return 0
	}
	// An interface may hold a pointer (an any holding a *Value): look
	// through both.
	if rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return 0
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return 0
		}
		rv = rv.Elem()
	}
	if rv.Type() == reflect.TypeOf(Value{}) {
		// A Value held by value, e.g. in a map, is not addressable: copy it.
		v := rv.Interface().(Value)
		return estimateReflectSize(v.getResolvedValue(), depth)
	}
	switch rv.Kind() {
	case reflect.String:
		return rv.Len()
	case reflect.Slice, reflect.Array:
		if depth == 0 {
			return rv.Len() * scalar
		}
		size := 0
		for i := 0; i < rv.Len(); i++ {
			size += estimateReflectSize(rv.Index(i), depth-1)
		}
		return size
	case reflect.Map:
		if depth == 0 {
			return rv.Len() * 2 * scalar
		}
		size := 0
		iter := rv.MapRange()
		for iter.Next() {
			size += estimateReflectSize(iter.Key(), depth-1) + estimateReflectSize(iter.Value(), depth-1)
		}
		return size
	case reflect.Struct:
		return rv.NumField() * scalar
	default:
		return scalar
	}
}
