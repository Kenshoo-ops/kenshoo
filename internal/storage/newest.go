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
