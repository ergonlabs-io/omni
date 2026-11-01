package checkpoint

func setMaxEntries(n int) int {
	old := maxEntries
	maxEntries = n
	return old
}
