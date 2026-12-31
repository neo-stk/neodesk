//go:build !windows

package httpx

func impossibleName(error) bool { return false }
