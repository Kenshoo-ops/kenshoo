package storage

// isNewer reports whether candidate should replace best as the newest backup. Listings can hold
// several objects with the same modification time (S3 reports whole seconds), so ties go to
// the greater key. That makes the answer independent of listing order and of map iteration order.
func isNewer(candidate, best Object) bool {
	if !candidate.LastModified.Equal(best.LastModified) {
		return candidate.LastModified.After(best.LastModified)
	}
	return candidate.Key > best.Key
}

// Listing is what Store.Recent returns: the number of matching objects and the newest few.
type Listing struct {
	// Count is how many objects match the prefix and suffix.
	Count int
	// Newest holds at most n of them, newest first (ties go to the greater key, as in isNewer).
	Newest []Object
}

// add counts o and keeps it in Newest if it is among the n newest seen so far. A listing may
// arrive in any order, so Newest is kept sorted as objects come in.
func (l *Listing) add(o Object, n int) {
	l.Count++
	if n <= 0 {
		return // nothing to keep; a negative n must not reach the slicing below
	}
	i := 0
	for i < len(l.Newest) && !isNewer(o, l.Newest[i]) {
		i++
	}
	l.Newest = append(l.Newest, Object{})
	copy(l.Newest[i+1:], l.Newest[i:])
	l.Newest[i] = o
	if len(l.Newest) > n {
		l.Newest = l.Newest[:n]
	}
}
