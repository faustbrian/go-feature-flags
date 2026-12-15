package featureflags

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Evaluator is a source a Flag evaluates against: a Snapshot or a *Fleet. It is
// sealed by an unexported method, so a Fleet keeps its freshness checks and
// degraded policies when evaluated through a handle.
type Evaluator interface {
	evaluate(key string, expected Type, context Context) (evaluationResult, error)
}

var (
	_ Evaluator = Snapshot{}
	_ Evaluator = (*Fleet)(nil)
)

// Flag is a typed handle for one feature key. Declare it once, typically as a
// package variable, and evaluate it at call sites without repeating the key or
// choosing a value type. A Flag is an immutable value safe for concurrent use;
// the zero Flag is not usable.
type Flag[T any] struct {
	key    string
	typ    Type
	decode func(Value) (T, error)
}

// BoolFlag returns a handle for a boolean feature.
func BoolFlag(key string) Flag[bool] {
	return Flag[bool]{key: key, typ: TypeBoolean, decode: func(value Value) (bool, error) {
		boolean, _ := value.booleanValue()
		return boolean, nil
	}}
}

// StringFlag returns a handle for a string feature.
func StringFlag(key string) Flag[string] {
	return Flag[string]{key: key, typ: TypeString, decode: func(value Value) (string, error) {
		text, _ := value.stringValue(TypeString)
		return text, nil
	}}
}

// IntegerFlag returns a handle for a signed 64-bit integer feature.
func IntegerFlag(key string) Flag[int64] {
	return Flag[int64]{key: key, typ: TypeInteger, decode: func(value Value) (int64, error) {
		integer, _ := value.integerValue()
		return integer, nil
	}}
}

// FloatFlag returns a handle for a float64 feature.
func FloatFlag(key string) Flag[float64] {
	return Flag[float64]{key: key, typ: TypeFloat, decode: func(value Value) (float64, error) {
		floating, _ := value.floatValue()
		return floating, nil
	}}
}

// DecimalFlag returns a handle for a decimal feature, evaluated as its exact
// canonical string.
func DecimalFlag(key string) Flag[string] {
	return Flag[string]{key: key, typ: TypeDecimal, decode: func(value Value) (string, error) {
		text, _ := value.stringValue(TypeDecimal)
		return text, nil
	}}
}

// StructuredFlag returns a handle for a JSON feature whose selected value is
// decoded into T with encoding/json. JSON fields unknown to T are ignored, and
// fields of T that are missing or renamed in the JSON decode to their zero
// values, so check required fields after evaluation. A JSON null, or a value
// that does not decode into T, is an evaluation error naming the key.
func StructuredFlag[T any](key string) Flag[T] {
	return Flag[T]{key: key, typ: TypeStructured, decode: func(value Value) (T, error) {
		var decoded T
		raw, _ := value.structuredValue()
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return decoded, errors.New("structured value is JSON null")
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return decoded, fmt.Errorf("decode structured value as %T: %w", decoded, err)
		}
		return decoded, nil
	}}
}

// Key returns the feature key the handle evaluates.
func (f Flag[T]) Key() string { return f.key }

// Type returns the native feature type the handle requires.
func (f Flag[T]) Type() Type { return f.typ }

// Evaluate evaluates the flag against source, a Snapshot or a *Fleet, with the
// same tenant, context, type, reason, freshness and degraded-policy rules as
// that source's method for the flag's type. A definition of another type is an
// error and is never coerced.
func (f Flag[T]) Evaluate(source Evaluator, context Context) (Detail[T], error) {
	if f.decode == nil {
		return Detail[T]{}, errors.New("feature flag handle is not initialized; construct it with a Flag constructor")
	}
	if fleet, isFleet := source.(*Fleet); source == nil || (isFleet && fleet == nil) {
		return Detail[T]{}, fmt.Errorf("feature %q: evaluation source is nil", f.key)
	}
	result, err := source.evaluate(f.key, f.typ, context)
	if err != nil {
		return Detail[T]{}, err
	}
	value, err := f.decode(result.value)
	if err != nil {
		return Detail[T]{}, fmt.Errorf("feature %q: %w", f.key, err)
	}

	return detailOf(value, result), nil
}
