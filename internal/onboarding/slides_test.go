package onboarding

import "testing"

func TestSlides(t *testing.T) {
	got := Slides(map[string]bool{SlideAccount: true})
	if len(got) != 2 || got[0].ID != SlideAccount || got[0].State != StateDone || got[1].ID != SlideBackup || got[1].State != StatePending {
		t.Fatalf("account done = %+v", got)
	}
	got = Slides(map[string]bool{})
	if got[0].State != StatePending || got[1].State != StatePending {
		t.Fatalf("nothing done = %+v", got)
	}
}
