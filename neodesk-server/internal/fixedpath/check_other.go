//go:build !windows

package fixedpath

func trusted() []string { return nil }

func check(string, string, []string) error { return nil }
