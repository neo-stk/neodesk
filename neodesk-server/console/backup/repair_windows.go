package backup

// ownedLike does nothing on Windows: a new file takes the rights of its
// folder, as the database did.
func ownedLike(_, _ string) error { return nil }
