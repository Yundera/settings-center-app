package onboarding

import "testing"

func TestSlides(t *testing.T) {
	got := Slides(map[string]bool{SlideAccount: true})
	if len(got) != 1 || got[0].ID != SlideAccount || got[0].State != StateDone {
		t.Fatalf("account done = %+v", got)
	}
	got = Slides(map[string]bool{})
	if len(got) != 1 || got[0].State != StatePending {
		t.Fatalf("nothing done = %+v", got)
	}
}
