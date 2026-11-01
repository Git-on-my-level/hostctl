//go:build !darwin

package boundedfs

// PrivateSize is unanswered off Darwin: no portable call reports how many of
// a file's extents are shared with reflinked copies.
func PrivateSize(string) (int64, bool, error) { return 0, false, nil }
