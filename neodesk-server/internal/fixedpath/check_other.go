//go:build !windows

package fixedpath

func trusted() []string { return nil }

func check(string, string, []string) error { return nil }

func lookReaders(string) error { return nil }

func makeFolder(string) error { return nil }

func mayMakeIn(string) bool { return true }
