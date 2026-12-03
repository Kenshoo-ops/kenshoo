package check

import (
	"context"
	"testing"
)

func runValue(t *testing.T, raw, expect string) Result {
	t.Helper()
	c, err := NewSQL("c", "SELECT 1", expect)
	if err != nil {
		t.Fatal(err)
	}
	return c.Run(context.Background(), &scalarQuerier{value: raw})
}

func TestResultCarriesTheExactNumberAndTheExpectation(t *testing.T) {
	// 2^53 + 1: a float64 would turn this into ...992.
	r := runValue(t, "9007199254740993", "> 0")
	if r.Status != Pass {
		t.Fatalf("status = %s, want pass", r.Status)
	}
	if r.Value != "9007199254740993" {
		t.Errorf("Value = %q, want every digit kept", r.Value)
	}
	if r.Expect != "> 0" {
		t.Errorf("Expect = %q, want %q", r.Expect, "> 0")
	}
}

func TestAFailedCheckStillReportsWhatItGot(t *testing.T) {
	if r := runValue(t, "0", "> 0"); r.Status != Fail || r.Value != "0" {
		t.Errorf("got status %s, value %q; want fail with value 0", r.Status, r.Value)
	}
}

func TestValueIsLeftOutWhenItCannotBeWrittenAsAJSONNumber(t *testing.T) {
	// "+5", ".5" and "007" are numbers to the check, so it can still pass; none is a JSON number.
	for _, raw := range []string{"+5", ".5", "007", "5."} {
		r := runValue(t, raw, "> 0")
		if r.Status != Pass {
			t.Errorf("%q: status = %s, want pass (the check judged it)", raw, r.Status)
		}
		if r.Value != "" {
			t.Errorf("%q: Value = %q, want it left out", raw, r.Value)
		}
	}
}

func TestValueNeverHoldsTextThatIsNotANumber(t *testing.T) {
	r := runValue(t, `secret row data`, "> 0")
	if r.Status != Error {
		t.Fatalf("status = %s, want error", r.Status)
	}
	if r.Value != "" {
		t.Errorf("Value = %q, want empty: it could be backup data", r.Value)
	}
	if r.Expect != "> 0" {
		t.Errorf("Expect = %q, want it set even when the check could not run", r.Expect)
	}
}
