package admission

import "sync"

// Budget bounds the bytes of requests held at one time.
type Budget struct {
	max  int64
	mu   sync.Mutex
	used int64
}

func NewBudget(max int64) *Budget { return &Budget{max: max} }

// Take reserves n bytes, or reports that there is no room. A request larger than the whole budget
// is let in when nothing else is held, so the budget never refuses it for good. The release func
// is to be called once.
func (b *Budget) Take(n int64) (release func(), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used > 0 && b.used+n > b.max {
		return nil, false
	}
	b.used += n
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.used -= n
	}, true
}
