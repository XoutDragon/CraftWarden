//go:build !unix && !windows

package system

// LockData does nothing here, so stop the panel before using reset-password.
func LockData(string) (func(), error) { return func() {}, nil }
