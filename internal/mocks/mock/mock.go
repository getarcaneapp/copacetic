// Package mock is a minimal replacement for the subset of
// github.com/stretchr/testify/mock used by this repository's tests.
// Matching and expectation semantics follow testify: expectations are matched
// in registration order, exhausted Once/Times expectations are skipped, and an
// unexpected call panics.
package mock

import (
	"bytes"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Anything matches any argument value.
const Anything = "mock.Anything"

// Arguments holds call arguments or return values.
type Arguments []any

// Get returns the value at index i.
func (a Arguments) Get(i int) any {
	if i >= len(a) {
		panic(fmt.Sprintf("mock: cannot get argument %d, only %d available", i, len(a)))
	}
	return a[i]
}

// Error returns the value at index i as an error (nil stays nil).
func (a Arguments) Error(i int) error {
	v := a.Get(i)
	if v == nil {
		return nil
	}
	err, ok := v.(error)
	if !ok {
		panic(fmt.Sprintf("mock: argument %d is %T, not error", i, v))
	}
	return err
}

// String returns the value at index i as a string.
func (a Arguments) String(i int) string {
	s, ok := a.Get(i).(string)
	if !ok {
		panic(fmt.Sprintf("mock: argument %d is %T, not string", i, a.Get(i)))
	}
	return s
}

// matches reports whether actual satisfies the expected arguments.
func (a Arguments) matches(actual Arguments) bool {
	if len(a) != len(actual) {
		return false
	}
	for i, expected := range a {
		switch e := expected.(type) {
		case argumentMatcher:
			if !e.matches(actual[i]) {
				return false
			}
		default:
			if e == Anything {
				continue
			}
			if !objectsAreEqual(expected, actual[i]) {
				return false
			}
		}
	}
	return true
}

func objectsAreEqual(expected, actual any) bool {
	if expected == nil || actual == nil {
		return expected == actual
	}
	eb, ok := expected.([]byte)
	if !ok {
		return reflect.DeepEqual(expected, actual)
	}
	ab, ok := actual.([]byte)
	if !ok {
		return false
	}
	if eb == nil || ab == nil {
		return eb == nil && ab == nil
	}
	return bytes.Equal(eb, ab)
}

type argumentMatcher struct {
	fn reflect.Value
}

func (m argumentMatcher) matches(actual any) bool {
	argType := m.fn.Type().In(0)
	var v reflect.Value
	if actual == nil {
		switch argType.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
			v = reflect.Zero(argType)
		default:
			return false
		}
	} else {
		v = reflect.ValueOf(actual)
		if !v.Type().AssignableTo(argType) {
			return false
		}
	}
	return m.fn.Call([]reflect.Value{v})[0].Bool()
}

// MatchedBy matches an argument when fn, a func(T) bool, returns true.
func MatchedBy(fn any) argumentMatcher { //nolint:revive // unexported return mirrors testify
	t := reflect.TypeOf(fn)
	if t == nil || t.Kind() != reflect.Func || t.NumIn() != 1 || t.NumOut() != 1 || t.Out(0).Kind() != reflect.Bool {
		panic(fmt.Sprintf("mock: MatchedBy requires func(T) bool, got %T", fn))
	}
	return argumentMatcher{fn: reflect.ValueOf(fn)}
}

// Call is one expectation registered with On, or one recorded invocation.
type Call struct {
	Method          string
	Arguments       Arguments
	ReturnArguments Arguments

	parent *Mock
	// repeatability: 0 unlimited, n>0 remaining calls, -1 exhausted.
	repeatability int
	totalCalls    int
	runFn         func(Arguments)
}

// Return sets the values returned by matching calls.
func (c *Call) Return(values ...any) *Call {
	c.parent.mu.Lock()
	defer c.parent.mu.Unlock()
	c.ReturnArguments = values
	return c
}

// Times limits the expectation to n matching calls and requires all of them.
func (c *Call) Times(n int) *Call {
	c.parent.mu.Lock()
	defer c.parent.mu.Unlock()
	c.repeatability = n
	return c
}

// Once is Times(1).
func (c *Call) Once() *Call { return c.Times(1) }

// Twice is Times(2).
func (c *Call) Twice() *Call { return c.Times(2) }

// Run calls fn with the actual arguments before returning.
func (c *Call) Run(fn func(args Arguments)) *Call {
	c.parent.mu.Lock()
	defer c.parent.mu.Unlock()
	c.runFn = fn
	return c
}

// Mock records expectations and calls. Embed it in a mock type.
type Mock struct {
	// Calls lists every invocation in order.
	Calls []Call

	mu            sync.Mutex
	expectedCalls []*Call
}

// On registers an expectation for method called with args.
func (m *Mock) On(method string, args ...any) *Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &Call{Method: method, Arguments: args, parent: m}
	m.expectedCalls = append(m.expectedCalls, c)
	return c
}

// Called records a call to the calling method and returns the matching
// expectation's return values. It panics when no expectation matches.
func (m *Mock) Called(args ...any) Arguments {
	pc, _, _, ok := runtime.Caller(1)
	if !ok {
		panic("mock: could not determine calling method")
	}
	name := runtime.FuncForPC(pc).Name()
	method := name[strings.LastIndex(name, ".")+1:]

	m.mu.Lock()
	var match, exhausted *Call
	for _, c := range m.expectedCalls {
		if c.Method != method || !c.Arguments.matches(args) {
			continue
		}
		if c.repeatability == -1 {
			exhausted = c
			continue
		}
		match = c
		break
	}
	if match == nil {
		m.mu.Unlock()
		if exhausted != nil {
			panic(fmt.Sprintf("mock: %s%v was called more times than expected (%d)", method, args, exhausted.totalCalls))
		}
		panic(fmt.Sprintf("mock: unexpected call %s%v", method, args))
	}
	switch {
	case match.repeatability == 1:
		match.repeatability = -1
	case match.repeatability > 1:
		match.repeatability--
	}
	match.totalCalls++
	m.Calls = append(m.Calls, Call{Method: method, Arguments: args, ReturnArguments: match.ReturnArguments})
	runFn, ret := match.runFn, match.ReturnArguments
	m.mu.Unlock()

	if runFn != nil {
		runFn(args)
	}
	return ret
}

// AssertExpectations fails t for every expectation that was not met.
func (m *Mock) AssertExpectations(t testing.TB) bool {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	ok := true
	for _, c := range m.expectedCalls {
		switch {
		case c.repeatability > 0:
			t.Errorf("mock: %s%v expected %d more call(s)", c.Method, c.Arguments, c.repeatability)
			ok = false
		case c.totalCalls == 0 && !m.calledLocked(c.Method, c.Arguments):
			t.Errorf("mock: expected call %s%v was not made", c.Method, c.Arguments)
			ok = false
		}
	}
	return ok
}

// AssertNotCalled fails t if method was called with matching arguments.
func (m *Mock) AssertNotCalled(t testing.TB, method string, args ...any) bool {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calledLocked(method, args) {
		t.Errorf("mock: %s%v should not have been called", method, args)
		return false
	}
	return true
}

func (m *Mock) calledLocked(method string, args Arguments) bool {
	for _, c := range m.Calls {
		if c.Method == method && args.matches(c.Arguments) {
			return true
		}
	}
	return false
}
