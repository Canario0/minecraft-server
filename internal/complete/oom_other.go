//go:build !linux

package complete

// firstToKill does nothing: only Linux chooses what to end when memory runs out.
func firstToKill(int) {}
