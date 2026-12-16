package onboarding

// The onboarding is one slide: the owner's local account. Backups start on a
// password the host makes and are finished from Maison (its notification and
// password dialog), so they have no slide any more. The page opens only on
// demand (?onboarding): Maison's local-account notification links there, and
// the owner may leave it ("Later"); nothing is recorded.

const (
	SlideAccount = "account" // done = the box is claimed (a local owner account exists)
)

// SlideIDs is the display order.
var SlideIDs = []string{SlideAccount}

const (
	StatePending = "pending"
	StateDone    = "done"
)

type Slide struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// Slides computes each slide's state. done maps a slide id to whether the box
// has settled it.
func Slides(done map[string]bool) []Slide {
	out := make([]Slide, 0, len(SlideIDs))
	for _, id := range SlideIDs {
		sl := Slide{ID: id, State: StatePending}
		if done[id] {
			sl.State = StateDone
		}
		out = append(out, sl)
	}
	return out
}
