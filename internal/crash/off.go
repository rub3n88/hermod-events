//go:build !crashtest

// Package crash marks the points where the crash tests kill the process. In a normal
// build the marks do nothing: the code that kills is not even compiled in.
package crash

// At marks a point.
func At(string) {}
