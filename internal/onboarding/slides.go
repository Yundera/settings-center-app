package onboarding

// The onboarding is one slide per topic. A slide is done when the box no
// longer needs anything from the owner on that topic. The wizard opens only on
// demand (?onboarding[=account|backup]): Maison's notifications link there,
// and the owner may leave it ("Later") at any slide; nothing is recorded.

const (
	SlideAccount = "account" // done = the box is claimed (a local owner account exists)
	SlideBackup  = "backup"  // done = backups ready, or switched off on purpose
)

// SlideIDs is the display order.
var SlideIDs = []string{SlideAccount, SlideBackup}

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
