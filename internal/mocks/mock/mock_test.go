package mock

import (
	"errors"
	"testing"
)

type fake struct{ Mock }

func (f *fake) Do(s string, n int) (string, error) {
	args := f.Called(s, n)
	return args.String(0), args.Error(1)
}

func (f *fake) Bytes(b []byte) error { return f.Called(b).Error(0) }

func TestMock(t *testing.T) {
	f := &fake{}
	errBoom := errors.New("boom")
	var seen []any
	f.On("Do", "a", 1).Return("first", nil).Once()
	f.On("Do", "a", Anything).Return("any", errBoom)
	f.On("Do", MatchedBy(func(s string) bool { return s == "b" }), 2).
		Run(func(args Arguments) { seen = args }).Return("matched", nil).Twice()

	if got, err := f.Do("a", 1); got != "first" || err != nil {
		t.Fatalf("first call = %q, %v", got, err)
	}
	// Once is exhausted, so the next expectation in order serves the call.
	if got, err := f.Do("a", 1); got != "any" || !errors.Is(err, errBoom) {
		t.Fatalf("second call = %q, %v", got, err)
	}
	for range 2 {
		if got, _ := f.Do("b", 2); got != "matched" {
			t.Fatalf("matched call = %q", got)
		}
	}
	if len(seen) != 2 || seen[0] != "b" {
		t.Fatalf("Run saw %v", seen)
	}
	assertPanics(t, func() { _, _ = f.Do("b", 2) })   // Twice exhausted
	assertPanics(t, func() { _, _ = f.Do("zzz", 9) }) // unexpected

	if !f.AssertExpectations(t) {
		t.Fatal("expectations should be met")
	}
	f.AssertNotCalled(t, "Do", "c", Anything)
	if len(f.Calls) != 4 || f.Calls[3].Arguments.Get(1) != 2 {
		t.Fatalf("Calls = %+v", f.Calls)
	}

	f.On("Bytes", []byte("x")).Return(nil)
	if err := f.Bytes([]byte("x")); err != nil {
		t.Fatal(err)
	}
}

func TestAssertExpectationsReportsUnmet(t *testing.T) {
	f := &fake{}
	f.On("Do", "a", 1).Return("", nil).Times(2)
	f.On("Do", "never", 0).Return("", nil)
	_, _ = f.Do("a", 1)

	rec := &recordingTB{TB: t}
	if f.AssertExpectations(rec) || rec.errors != 2 {
		t.Fatalf("AssertExpectations reported %d errors, want 2", rec.errors)
	}
	rec = &recordingTB{TB: t}
	if f.AssertNotCalled(rec, "Do", "a", Anything) || rec.errors != 1 {
		t.Fatal("AssertNotCalled should fail for a made call")
	}
}

type recordingTB struct {
	testing.TB
	errors int
}

func (r *recordingTB) Errorf(string, ...any) { r.errors++ }
func (r *recordingTB) Helper()               {}

func assertPanics(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}
