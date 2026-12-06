//go:build !unix

package dirmigrate

func foreignHome(string) bool { return false }
